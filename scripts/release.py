"""Build and qualify local release candidates. Never upload or publish."""

import argparse
import gzip
import hashlib
import io
import json
import os
import posixpath
import re
import subprocess
import sys
import tarfile
import tempfile
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
VERSION = "v1.0.0-rc.1"
PLATFORM = "linux/amd64"
GO = "go1.27.4"
SOURCES = ("sqlserver", "postgresql")
# A separate, explicit build per target. No arbitrary tags or combined edition.
EDITIONS = {
    "base": ("oceanbase", "oceanbase_mysql", "TestOceanBaseFixture"),
    "dm8": ("dm8", "dm8", "TestDM8Fixture"),
    "kingbasees": ("kingbasees", "kingbasees", "TestKingbaseFixture"),
}
BINARIES = ("dbark", "adapter-probe")
ENDPOINTS = {
    "sqlserver": "source/sqlserver",
    "postgresql": "source/postgresql",
    "oceanbase_mysql": "targets/oceanbase_mysql",
    "dm8": "dm8/gateway",
    "kingbasees": "targets/kingbasees",
}
CONNECTION = ("authentication", "tls_verify", "cancel_semantics")
WRITES = (
    "transactional_insert_with_ledger",
    "golden_write",
    "commit_reconciliation",
    "transactional_bulk_with_ledger",
    "batch_stop_on_error",
    "bulk_golden_write",
    "bulk_commit_reconciliation",
    "reliable_chunk_recovery",
)


def check(ok, message):
    if not ok:
        raise ValueError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def document(value):
    return (
        json.dumps(value, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
    ).encode()


def read(path):
    return json.loads(path.read_bytes())


def run(*args, env=None):
    return subprocess.check_output(args, cwd=ROOT, env=env)


def go(edition, *args, env=None):
    prefix = [sys.executable, "scripts/with-gokb.py"] if edition == "kingbasees" else []
    return run(*prefix, "go", *args, env=env)


def build(edition, folder):
    settings = json.loads(
        run("go", "env", "-json", "GOHOSTOS", "GOHOSTARCH", "GOVERSION")
    )
    check(
        settings["GOHOSTOS"] + "/" + settings["GOHOSTARCH"] == PLATFORM
        and settings["GOVERSION"] == GO,
        "unqualified client platform or toolchain",
    )
    tag = EDITIONS[edition][0]
    dest = folder / tag
    dest.mkdir(mode=0o700)
    go(
        edition,
        "build",
        "-trimpath",
        "-mod=readonly",
        "-buildvcs=false",
        "-tags=" + tag,
        "-ldflags=-X github.com/whynpc9/dbark/internal/cli.releaseVersion=" + VERSION,
        "-o",
        dest,
        "./cmd/dbark",
        "./cmd/adapter-probe",
    )
    return dest


def identity(edition, binaries):
    builds = json.loads(
        go(
            edition,
            "run",
            "-mod=readonly",
            "-tags=" + EDITIONS[edition][0],
            "./internal/cmd/probe-builds",
            "-native-dir",
            binaries,
        )
    )
    info = json.loads(run(binaries / "dbark", "version", "--verbose"))
    check(
        info["version"] == VERSION
        and info["adapters"] == [*SOURCES, EDITIONS[edition][1]]
        and info["build"]
        == {"os": "linux", "arch": "amd64", "go_version": GO, "modified": False},
        "wrong release identity",
    )
    # Rebuild the harness used to interrupt transactions. It is evidence
    # only and never lives alongside the two deliverable executables.
    with tempfile.TemporaryDirectory() as tmp:
        fault = Path(tmp) / "dbark"
        go(
            edition,
            "build",
            "-trimpath",
            "-mod=readonly",
            "-buildvcs=false",
            "-tags=" + EDITIONS[edition][0] + ",dbarkfaults",
            "-o",
            fault,
            "github.com/whynpc9/dbark/cmd/dbark",
        )
        fault_hash = digest(fault.read_bytes())
    return {
        "version": VERSION,
        "edition": edition,
        "platform": PLATFORM,
        "build_tag": EDITIONS[edition][0],
        "toolchain": GO,
        "cgo_enabled": "0",
        "fault_injection_executable_sha256": fault_hash,
        "protocols": info["protocols"],
        "imported_libraries": {
            name: builds[name]["imported_libraries"] for name in BINARIES
        },
        "sha256": {name: builds[name]["executable_sha256"] for name in BINARIES}
        | {name: digest((ROOT / name).read_bytes()) for name in ("go.mod", "go.sum")},
    }


def probe_summary(edition, binaries, directory):
    # Retain only named synthetic checks. No test logs, DSNs or local paths.
    result = identity(edition, binaries)
    probes = result["probes"] = {}
    target = EDITIONS[edition][1]
    for endpoint in (*SOURCES, target):
        name = "gateway" if endpoint == "dm8" else endpoint
        sub = directory / ("target" if endpoint == target else "sources") / name
        profile = read(sub / "profile.json")
        raw = (sub / "evidence.json").read_bytes()
        evidence = json.loads(raw)
        expected = read(ROOT / "evidence" / ENDPOINTS[endpoint] / "profile.json")
        check(
            profile["environment"] == expected["environment"]
            and profile["environment_fingerprint"]
            == expected["environment_fingerprint"]
            == evidence["environment_fingerprint"]
            and profile["evidence_sha256"] == digest(raw)
            and evidence["executable_sha256"] == result["sha256"]["adapter-probe"],
            "probe mismatch for " + endpoint,
        )
        observed = {}
        for key in CONNECTION + (WRITES if endpoint == target else ()):
            cap = profile["capabilities"][key]
            check(
                cap["state"] == "supported" and cap["provenance"] == "tested",
                "unverified " + key,
            )
            observed[key] = evidence["observations"][key]
        probes[endpoint] = {
            "executable_sha256": evidence["executable_sha256"],
            "observed_at": evidence["observed_at"],
            "profile_id": profile["profile_id"],
            "environment_fingerprint": evidence["environment_fingerprint"],
            "evidence_sha256": digest(raw),
            "tested": observed,
        }
    return result


def qualify(edition, binaries, directory):
    tag, target, test = EDITIONS[edition]
    # Keep all evidence from this invocation separate from any earlier run.
    env = dict(
        os.environ,
        DBARK_RELEASE_BIN=str(binaries),
        DBARK_INTEGRATION="1",
        DBARK_SOURCE_EVIDENCE=str(directory / "sources"),
        DBARK_TARGET_EVIDENCE=str(directory / "target"),
        DBARK_DM8_EVIDENCE=str(directory / "target"),
    )
    env["DBARK_" + tag.upper() + "_INTEGRATION"] = "1"
    for part in ("sources", "target"):
        (directory / part).mkdir()
    print("Running source and target probes", file=sys.stderr)
    go(
        edition,
        "test",
        "-trimpath",
        "-mod=readonly",
        "-tags=" + tag,
        "-count=1",
        "-timeout=15m",
        "-run",
        "^(TestSourceFixtures|" + test + ")$",
        "./cmd/adapter-probe",
        env=env,
    )
    evidence = directory / "evidence"
    record = probe_summary(edition, binaries, directory)
    validate_probes(edition, record)
    for source in SOURCES:
        route = source + "-" + target
        folder = evidence / "pilot" / route
        folder.mkdir(parents=True)
        raw = run(
            "go",
            "run",
            "-mod=readonly",
            "./internal/cmd/acceptance",
            "-route",
            route,
            env=env,
        )
        validate_pilot(json.loads(raw), record, source, target)
        (folder / "acceptance.json").write_bytes(raw)
    (evidence / "release").mkdir()
    (evidence / "release" / (edition + ".json")).write_bytes(document(record))
    return evidence


def validate_probes(edition, record):
    target = EDITIONS[edition][1]
    probes = record["probes"]
    check(set(probes) == {*SOURCES, target}, "incomplete probe coverage")
    for endpoint, probe in probes.items():
        check(
            set(probe)
            == {
                "executable_sha256",
                "observed_at",
                "profile_id",
                "environment_fingerprint",
                "evidence_sha256",
                "tested",
            },
            "unexpected probe summary fields for " + endpoint,
        )
        # Go records UTC timestamps with up to nine fractional digits.
        timestamp = probe["observed_at"]
        check(
            isinstance(timestamp, str)
            and re.fullmatch(
                r"[0-9]{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z", timestamp
            ),
            "missing probe timestamp for " + endpoint,
        )
        datetime.strptime(timestamp[:19] + "Z", "%Y-%m-%dT%H:%M:%S%z")
        folder = ROOT / "evidence" / ENDPOINTS[endpoint]
        profile = read(folder / "profile.json")
        reference = read(folder / "evidence.json")
        required = CONNECTION + (WRITES if endpoint == target else ())
        check(
            probe["executable_sha256"] == record["sha256"]["adapter-probe"]
            and probe["environment_fingerprint"] == profile["environment_fingerprint"]
            and probe["tested"] == {k: reference["observations"][k] for k in required}
            and all(
                re.fullmatch("[a-f0-9]{64}", probe[key])
                for key in ("evidence_sha256", "profile_id")
            ),
            "missing or changed probe check for " + endpoint,
        )


def validate_pilot(doc, record, source, target):
    # The Go acceptance tests also compare all case selectors and goldens
    # against the current suite. Bind that proof to the actual release bytes.
    pilot = doc["pilot"]
    client = pilot["client"]
    check(
        doc["route"] == source + "-" + target
        and doc["scope"] == "restricted_pilot"
        and client["os"] + "/" + client["arch"] == record["platform"] == PLATFORM
        and client["go_version"] == record["toolchain"] == GO
        and client["cgo_enabled"] == "0"
        and client["executable_sha256"] == record["sha256"]["dbark"]
        and client["fault_injection_executable_sha256"]
        == record["fault_injection_executable_sha256"]
        and client["executable_sha256"] != client["fault_injection_executable_sha256"],
        f"pilot for another client on {source}-{target}",
    )
    for field, endpoint in (("source", source), ("target", target)):
        profile = read(ROOT / "evidence" / ENDPOINTS[endpoint] / "profile.json")
        env = profile["environment"]
        check(
            pilot[field]["adapter"] == env["adapter"] == endpoint
            and pilot[field]["driver"] == env["driver"]
            and pilot[field]["profile_id"] == profile["profile_id"]
            and pilot[field]["product_version"] == env["product_version"]
            and pilot[field]["mode"] == env["mode"],
            "endpoint mismatch",
        )
    results = {c["id"]: c["outcome"] for c in doc["cases"]}
    expected = {
        f"{prefix}{n:02}": "passed"
        for prefix, count in (("F", 12), ("R-T", 19), ("V", 15))
        for n in range(1, count + 1)
    }
    if source == "sqlserver":
        expected["F07"] = "not_applicable"
    check(
        len(results) == len(doc["cases"]) and results == expected,
        "incomplete acceptance matrix",
    )


def support(edition):
    matrix = {}
    for variant, (_, target, _) in EDITIONS.items():
        record = read(ROOT / "evidence/release" / (variant + ".json"))
        check(
            record["version"] == VERSION
            and record["edition"] == variant
            and record["build_tag"] == EDITIONS[variant][0],
            "wrong edition or version",
        )
        validate_probes(variant, record)
        for source in SOURCES:
            route = source + "-" + target
            path = ROOT / "evidence/pilot" / route / "acceptance.json"
            doc = read(path)
            validate_pilot(doc, record, source, target)
            matrix[route] = {
                "scope": doc["scope"],
                "edition": variant,
                "included": edition == variant,
                "client_sha256": record["sha256"]["dbark"],
                "acceptance_sha256": digest(path.read_bytes()),
                "source": doc["pilot"]["source"],
                "target": doc["pilot"]["target"],
                "full_verification": doc["pilot"]["full_verification"],
                "approved_changes": doc["pilot"]["approved_changes"],
                "unverified": doc["pilot"]["environment_unverified"],
                "pending": doc["pilot"]["application_cutover_pending"],
            }
    return {
        "client": PLATFORM,
        "other_clients": "unverified",
        "write_strategy": "prepared_row",
        "production_cutover": False,
        "routes": matrix,
    }


# Only explicitly inventoried modules may be included. These labels identify
# upstream notices and do not imply human clearance for redistribution.
LICENSES = read(ROOT / "evidence/release/licenses.json")


def driver_locks():
    return {
        kind: read(ROOT / "evidence" / folder / "profile.json")["environment"]["driver"]
        for kind, folder in ENDPOINTS.items()
    }


def modules(edition, binaries):
    known = {kind: d["module"] for kind, d in driver_locks().items()}
    required = {known[k] for k in (*SOURCES, EDITIONS[edition][1])}
    selected = {}
    for name in BINARIES:
        metadata = json.loads(run("go", "version", "-m", "-json", binaries / name))
        settings = {item["Key"]: item["Value"] for item in metadata["Settings"]}
        check(
            metadata["Path"] == "github.com/whynpc9/dbark/cmd/" + name
            and metadata["GoVersion"] == GO
            and settings["-tags"] == EDITIONS[edition][0]
            and settings["CGO_ENABLED"] == "0"
            and settings["GOOS"] + "/" + settings["GOARCH"] == PLATFORM
            and settings["GOAMD64"] == "v1",
            "wrong binary metadata",
        )
        for dep in metadata["Deps"]:
            path = dep["Path"]
            check(
                "Replace" not in dep
                and path in LICENSES
                and dep["Version"] == LICENSES[path]["version"]
                and dep.get("Sum"),
                "unlocked or unlicensed module: " + path,
            )
            item = selected.setdefault(path, {"Sum": dep["Sum"], "linked_by": []})
            check(item["Sum"] == dep["Sum"], "different module checksums: " + path)
            item["linked_by"].append(name)
        linked = {d["Path"] for d in metadata["Deps"]}
        check(
            linked.intersection(known.values()) == required,
            "missing driver or unexpected vendor module",
        )
    return selected


def inventory(edition, binaries, files):
    selected = modules(edition, binaries)
    root = Path(run("go", "env", "GOROOT").decode().strip())
    for notice in ("LICENSE", "PATENTS"):
        files["licenses/Go/" + notice] = (root / notice).read_bytes()
    drivers = {d["module"]: d for d in driver_locks().values()}
    cache = Path(run("go", "env", "GOMODCACHE").decode().strip())
    result = []
    for path, dep in sorted(selected.items()):
        lock = LICENSES[path]
        version = lock["version"]
        # All modules in the allowlist have lowercase paths and versions.
        folder = cache / (path + "@" + version)
        archive = cache / "cache/download" / path / "@v" / (version + ".zip")
        if path == "kingbase.com/gokb":
            # Evidence pins the original licensed ZIP, not the temporary Go module.
            archive = Path(os.environ["GOKB_ZIP"])
        checksum = digest(archive.read_bytes())
        check(checksum == lock["zip_sha256"], "different module archive: " + path)
        if path in drivers:
            d = drivers[path]
            check(
                version == d["version"]
                and checksum == d["zip_sha256"]
                and dep["Sum"] == d["go_sum"],
                "driver does not match tested archive: " + path,
            )
        texts = []
        for notice in lock["notices"]:
            check(
                notice in ("LICENSE", "LICENSE.txt", "NOTICE", "PATENTS"),
                "unknown notice",
            )
            filename = "licenses/" + path + "/" + notice
            files[filename] = (folder / notice).read_bytes()
            texts.append(filename)
        check(texts or lock["license"] == "NOASSERTION", "missing license: " + path)
        result.append(
            {
                "module": path,
                "version": version,
                "linked_by": dep["linked_by"],
                "go_sum": dep["Sum"],
                "zip_sha256": checksum,
                "license": lock["license"],
                "notices": texts,
                "driver": path in drivers,
            }
        )
    return {
        "format_version": 1,
        "dbark": {"version": VERSION, "license": "NOASSERTION"},
        "go": {"version": GO, "license": "BSD-3-Clause"},
        "modules": result,
        "redistribution": "not_cleared",
        "public_distribution": False,
    }


# Package an explicit allowlist, never the working tree, test fixtures,
# production profiles, pilot inputs, raw logs, keys or a private driver ZIP.
MANUALS = (
    "README.md",
    "docs/release.md",
    "docs/prog.md",
    "docs/prog-skills.md",
    "docs/prog-procedures.md",
    "docs/prog-triggers.md",
    "docs/prog-prereq.md",
    "docs/prog-deploy.md",
    "docs/prog-readonly.md",
    "docs/oceanbase-mysql.md",
    "docs/cross-routes.md",
    "docs/sqlserver-dm8-pilot.md",
    "docs/postgresql-kingbasees-pilot.md",
    "evidence/README.md",
    "evidence/dm8/README.md",
    "evidence/targets/README.md",
    "evidence/programmability/README.md",
    "evidence/source/README.md",
    "evidence/package/README.md",
    "evidence/transfer/README.md",
    "evidence/cleanup/README.md",
    "evidence/ownership/README.md",
    "evidence/resources/README.md",
    "evidence/recovery/README.md",
    "evidence/continuity/README.md",
    "evidence/performance/README.md",
)
EXAMPLES = {
    "base": ("sqlserver-oceanbase_mysql", "postgresql-oceanbase_mysql"),
    "dm8": ("migration", "postgresql-dm8"),
    "kingbasees": ("sqlserver-kingbasees", "postgresql-kingbasees"),
}

SKILLS = (
    "dbark-prog",
    "dbark-prog-translate",
    "dbark-prog-test",
    "dbark-prog-diagnose",
    "dbark-prog-review",
)
CARDS = {"tsql-to-dm8": "dm8"}


def skill_files(binary_hash):
    # Deliberately use a fixed header and explicit paths. No YAML dependency
    # or glob that could collect an agent's drafts, hidden tests or settings.
    files = {}

    def include(name):
        path = "skills/" + name
        src = ROOT / path
        check(
            src.resolve() == src and src.is_file(), "missing or linked skill: " + path
        )
        files[path] = src.read_bytes()
        return files[path].decode("utf-8")

    for name in SKILLS:
        body = include(name + "/SKILL.md")
        header = (
            "---\nname: "
            + name
            + "\ndescription: "
            + r"[^:\n<>#\s][^:\n<>#]{0,1023}"
            + "\nmetadata:\n"
            + '  version: "'
            + re.escape(VERSION)
            + '"\n---\n'
        )
        check(
            re.match(header, body) and body.split("\n---\n", 1)[1].strip(),
            "invalid skill header or version: " + name,
        )
    include("dbark-prog-test/references/effects.md")
    profiles = {}
    for route, target in CARDS.items():
        text = include("dbark-prog-translate/references/" + route + ".md")
        folder = ROOT / "evidence/programmability" / target
        profile = read(folder / "profile.json")
        profiles[route] = profile["profile_id"]
        check(
            "dbark `" + VERSION + "`" in text and profiles[route] in text,
            "wrong skill card version or profile: " + route,
        )
        proof = (folder / "evidence.json").read_bytes()
        check(digest(proof) == profile["evidence_sha256"], "wrong skill card evidence")
        if route == "tsql-to-dm8":
            validate_dm_card(
                text, profile["capabilities"], json.loads(proof)["observations"]
            )
    for path, data in files.items():
        for ref in re.findall(r"\]\(([^)\s]+)\)", data.decode()):
            name = posixpath.normpath(posixpath.join(posixpath.dirname(path), ref))
            check(name in files, "unpackaged skill reference: " + path)
    files["skills/manifest.json"] = document(
        {
            "format_version": 1,
            "dbark_version": VERSION,
            "dbark_sha256": binary_hash,
            "profile_ids": profiles,
            "sha256": {path: digest(data) for path, data in files.items()},
        }
    )
    return files


def validate_dm_card(text, capabilities, observations):
    links = dict(re.findall(r"^\[(\w+)\]: (https://\S+)$", text, re.MULTILINE))
    rows = [line for line in text.splitlines() if line.startswith("|")][2:]
    check(rows, "empty dialect card")
    for row in rows:
        match = re.fullmatch(
            r"\| (documented|tested) \| `P/(prog_\w+)` \| .+ \| (.+) \|", row
        )
        check(match, "missing provenance in dialect card")
        source, name, evidence = match.groups()
        ids = re.findall(r"\]\[(\w+)\]", evidence)
        check(
            name in capabilities and ids and all(i in links for i in ids),
            "missing capability or reference in dialect card",
        )
        if source == "tested":
            check(
                capabilities[name]["provenance"] == "tested"
                and observations.get(name)
                and "probe" in ids,
                "unmeasured claim in dialect card",
            )
        else:
            check(
                all(
                    links[i].startswith(
                        (
                            "https://learn.microsoft.com/",
                            "https://eco.dameng.com/document/",
                        )
                    )
                    for i in ids
                ),
                "missing documentation in dialect card",
            )


def manual(path, members):
    # Keep the operating instructions local. Links to source-only files,
    # e.g. test fixtures, should still work outside a repository checkout.
    def link(match):
        url = match[1]
        if url.startswith(("#", "https:", "http:")):
            return match[0]
        file, mark, anchor = url.partition("#")
        target = posixpath.normpath(posixpath.join(posixpath.dirname(path), file))
        if target in members:
            return match[0]
        return (
            "](https://github.com/whynpc9/dbark/blob/main/"
            + target
            + mark
            + anchor
            + ")"
        )

    return re.sub(r"\]\(([^)\s]+)\)", link, (ROOT / path).read_text()).encode()


def package_files(edition, binaries):
    release = ROOT / "evidence/release" / (edition + ".json")
    record = read(release)
    check(
        {k: v for k, v in record.items() if k != "probes"}
        == identity(edition, binaries),
        "different release bytes or build inputs, run qualification",
    )
    matrix = support(edition)
    files = {"bin/" + name: (binaries / name).read_bytes() for name in BINARIES}
    for name in BINARIES:
        check(
            digest(files["bin/" + name]) == record["sha256"][name],
            "binary changed after inspection",
        )
    files["build.json"] = document(record)
    files.update(skill_files(record["sha256"]["dbark"]))
    files["support.json"] = document(matrix)
    files["sbom.json"] = document(inventory(edition, binaries, files))
    baseline = "evidence/performance/baseline.json"
    files[baseline] = (ROOT / baseline).read_bytes()
    for path in ("go.mod", "go.sum"):
        files[path] = (ROOT / path).read_bytes()
        check(digest(files[path]) == record["sha256"][path], "module lock changed")
    for name in EXAMPLES[edition]:
        path = "examples/" + name + ".yaml"
        result = json.loads(run(binaries / "dbark", "check-config", "--config", path))
        check(result["status"] == "config_valid", "invalid sample configuration")
        files[path] = (ROOT / path).read_bytes()
    manuals = set(MANUALS)
    for name, route in matrix["routes"].items():
        if route["included"]:
            path = "evidence/pilot/" + name + "/acceptance.json"
            files[path] = (ROOT / path).read_bytes()
            check(digest(files[path]) == route["acceptance_sha256"], "pilot changed")
            manuals.add("evidence/pilot/" + name + "/README.md")
    for path in manuals:
        files[path] = manual(path, manuals | files.keys())
    files["SHA256SUMS"] = "".join(
        f"{digest(data)}  {path}\n" for path, data in sorted(files.items())
    ).encode()
    return files


def archive(files, path):
    # Deterministic tar headers, gzip timestamp and order. Refuse to expose
    # a final pathname until all members have been read back successfully.
    with (
        path.open("xb") as f,
        gzip.GzipFile(fileobj=f, filename="", mode="wb", mtime=0) as gz,
        tarfile.open(fileobj=gz, mode="w") as tar,
    ):
        for name, data in sorted(files.items()):
            member = tarfile.TarInfo(name)
            member.mode = 0o700 if name.startswith("bin/") else 0o600
            member.size = len(data)
            tar.addfile(member, io.BytesIO(data))
    with tarfile.open(path) as tar:
        check(tar.getnames() == sorted(files), "wrong package contents")
        for item in tar:
            check(
                item.isfile() and tar.extractfile(item).read() == files[item.name],
                "archive readback failed",
            )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=("qualify", "package"))
    parser.add_argument("--edition", choices=EDITIONS, default="base")
    args = parser.parse_args()
    os.umask(0o077)
    os.chdir(ROOT)
    check(
        os.getenv("GOOS", "linux") == "linux"
        and os.getenv("GOARCH", "amd64") == "amd64",
        "cross builds are not release candidates",
    )
    os.environ.update(
        CGO_ENABLED="0",
        GOAMD64="v1",
        GOTOOLCHAIN="local",
        GOWORK="off",
        GOFLAGS="",
        GOENV="off",
    )
    for name in (
        "GOOS",
        "GOARCH",
        "GOEXPERIMENT",
        "DBARK_RELEASE_BIN",
        "DBARK_PILOT_RECORD",
        "DBARK_BASELINE_OUT",
    ):
        os.environ.pop(name, None)
    out = ROOT / "bin"
    out.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        folder = Path(tmp)
        binaries = build(args.edition, folder)
        go(args.edition, "mod", "verify")
        if args.operation == "qualify":
            destination = out / ("qualification-" + args.edition)
            check(
                not destination.exists(),
                "review and move previous qualification results first",
            )
            data = qualify(args.edition, binaries, folder)
            data.rename(destination)
            print("Review qualified evidence in", destination)
            return
        run(
            "go",
            "test",
            "-mod=readonly",
            "-count=1",
            "-run",
            "^TestPublished",
            "./internal/cmd/acceptance",
            "./internal/testkit/baseline",
        )
        files = package_files(args.edition, binaries)
        filename = (
            "dbark-" + VERSION + "-" + args.edition + "-linux-amd64-internal.tar.gz"
        )
        candidate = folder / filename
        archive(files, candidate)
        candidate.replace(out / filename)
        print(digest((out / filename).read_bytes()), " bin/" + filename)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as err:
        sys.exit(f"release gate failed: {err}")

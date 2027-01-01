"""Release gate regressions use checked-in receipts, not vendor SDKs."""

import io
import json
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import release


def base_record():
    return release.read(release.ROOT / "evidence/release/base.json")


class QualificationTest(unittest.TestCase):
    def test_six_independent_results_and_two_included_routes(self):
        for edition, (_, target, _) in release.EDITIONS.items():
            with self.subTest(edition=edition):
                support = release.support(edition)
                self.assertFalse(support["production_cutover"])
                self.assertEqual(support["other_clients"], "unverified")
                self.assertEqual(len(support["routes"]), 6)
                for route, item in support["routes"].items():
                    self.assertEqual(item["included"], route.endswith("-" + target))
                    self.assertEqual(item["scope"], "restricted_pilot")
                    self.assertTrue(item["pending"])

    def test_no_reuse_of_other_platform_faults_or_incomplete_recovery(self):
        target = "oceanbase_mysql"
        path = (
            release.ROOT / "evidence/pilot/postgresql-oceanbase_mysql/acceptance.json"
        )
        record = base_record()
        for problem in (
            "os",
            "arch",
            "hash",
            "faults",
            "stale_harness",
            "skip",
            "duplicate",
            "driver",
            "missing",
        ):
            with self.subTest(problem=problem):
                doc = release.read(path)
                pilot = doc["pilot"]
                client = pilot["client"]
                if problem in ("os", "arch"):
                    client[problem] = "unverified"
                elif problem == "hash":
                    client["executable_sha256"] = "0" * 64
                elif problem == "faults":
                    client["fault_injection_executable_sha256"] = client[
                        "executable_sha256"
                    ]
                elif problem == "stale_harness":
                    client["fault_injection_executable_sha256"] = "0" * 64
                elif problem == "skip":
                    next(c for c in doc["cases"] if c["id"] == "R-T06")["outcome"] = (
                        "skipped"
                    )
                elif problem == "duplicate":
                    doc["cases"].append(doc["cases"][0])
                elif problem == "driver":
                    pilot["target"]["driver"]["zip_sha256"] = "0" * 64
                else:
                    doc["cases"].pop()
                with self.assertRaises(ValueError):
                    release.validate_pilot(doc, record, "postgresql", target)

    def test_probe_requires_cancellation_and_all_write_contracts(self):
        for key in (*release.CONNECTION, *release.WRITES):
            with self.subTest(check=key):
                record = base_record()
                del record["probes"]["oceanbase_mysql"]["tested"][key]
                with self.assertRaises(ValueError):
                    release.validate_probes("base", record)

    def test_probe_must_match_the_exact_binary_and_environment(self):
        for key in ("executable_sha256", "environment_fingerprint"):
            with self.subTest(key=key):
                record = base_record()
                record["probes"]["postgresql"][key] = "0" * 64
                with self.assertRaises(ValueError):
                    release.validate_probes("base", record)

    def test_probe_summary_refuses_raw_data_and_invalid_timestamps(self):
        for change in (
            {"dsn": "must not enter build.json"},
            {"observed_at": "not a measurement"},
            {"observed_at": "2027-02-31T00:00:00Z"},
        ):
            with self.subTest(change=change):
                record = base_record()
                record["probes"]["sqlserver"].update(change)
                with self.assertRaises(ValueError):
                    release.validate_probes("base", record)

    def test_package_rejects_other_binaries_or_module_lock(self):
        for key in ("dbark", "adapter-probe", "go.mod", "go.sum"):
            info = base_record()
            del info["probes"]
            info["sha256"][key] = "0" * 64
            with (
                self.subTest(key=key),
                patch.object(release, "identity", return_value=info),
                self.assertRaisesRegex(ValueError, "different release"),
            ):
                release.package_files("base", Path("."))

    def test_public_distribution_and_arbitrary_tags_are_not_options(self):
        for flag in ("--public", "--edition=dm8,kingbasees", "--edition=dbarkfaults"):
            with (
                patch("sys.argv", ["release.py", "package", flag]),
                patch("sys.stderr", io.StringIO()),
            ):
                with self.assertRaises(SystemExit) as exc:
                    release.main()
                self.assertEqual(exc.exception.code, 2)

    def test_no_vendor_driver_or_replacement_in_base(self):
        metadata = {
            "GoVersion": release.GO,
            "Settings": [
                {"Key": k, "Value": v}
                for k, v in {
                    "-tags": "oceanbase",
                    "CGO_ENABLED": "0",
                    "GOOS": "linux",
                    "GOARCH": "amd64",
                    "GOAMD64": "v1",
                }.items()
            ],
            "Deps": [
                {
                    "Path": p,
                    "Version": release.LICENSES[p]["version"],
                    "Sum": "h1:fixture",
                }
                for p in (
                    "github.com/microsoft/go-mssqldb",
                    "github.com/jackc/pgx/v5",
                    "github.com/go-sql-driver/mysql",
                )
            ],
        }

        def version(*args):
            return json.dumps(
                {**metadata, "Path": "github.com/whynpc9/dbark/cmd/" + args[-1].name}
            ).encode()

        with patch.object(release, "run", side_effect=version):
            self.assertEqual(len(release.modules("base", Path("."))), 3)
            for dep in ("kingbase.com/gokb", "gitee.com/chunanyong/dm", "unknown"):
                metadata["Deps"].append(
                    {
                        "Path": dep,
                        "Version": release.LICENSES.get(dep, {}).get("version"),
                        "Sum": "h1:fixture",
                    }
                )
                with self.assertRaises(ValueError):
                    release.modules("base", Path("."))
                metadata["Deps"].pop()
            original = metadata["Deps"][0]["Version"]
            metadata["Deps"][0]["Version"] = "v999.0.0"
            with self.assertRaises(ValueError):
                release.modules("base", Path("."))
            metadata["Deps"][0]["Version"] = original
            metadata["Deps"][0]["Replace"] = {"Path": "local"}
            with self.assertRaises(ValueError):
                release.modules("base", Path("."))

    def test_deterministic_private_archive(self):
        files = {"bin/dbark": b"one", "bin/adapter-probe": b"two", "build.json": b"{}"}
        with tempfile.TemporaryDirectory() as d:
            a, b = Path(d) / "a", Path(d) / "b"
            release.archive(files, a)
            release.archive(dict(reversed(list(files.items()))), b)
            self.assertEqual(a.read_bytes(), b.read_bytes())
            with tarfile.open(a) as tar:
                for member in tar:
                    self.assertEqual(
                        member.mode, 0o700 if member.name.startswith("bin/") else 0o600
                    )
                    self.assertTrue(member.isfile())


if __name__ == "__main__":
    unittest.main()

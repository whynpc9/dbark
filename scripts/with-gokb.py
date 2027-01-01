"""Run a build with an operator-provided KES source archive. No source edits."""

import hashlib
import json
import os
import subprocess
import sys
import tempfile
from io import BytesIO
from pathlib import Path
from zipfile import ZipFile

MODULE = "kingbase.com/gokb"
VERSION = "v0.0.0-kes.9.4.19.4"
ARCHIVE = "4dc11d4a114737e83554acb8efba3cf71067d93aab0cd601693cb77e1a06eee6"
SUM = "h1:dnk5Blc98QxHRBz47PRbqeSTRnWja67Mk3Jddw/IJOg="
MOD_SUM = "h1:JtulKSVLRmF5Kvn3hraxErtMErnQlKKXPotQ71rR0ok="


def stage(tmp, archive):
    with archive.open("rb") as src:
        data = src.read(1 << 20)
    if len(data) == 1 << 20 or hashlib.sha256(data).hexdigest() != ARCHIVE:
        sys.exit("Gokb source ZIP does not match the V009R004C019B0004 lock")

    # Present only the verified package as an immutable local Go module.
    # A local replace would lose the linked h1 sum in Go's build metadata.
    proxy = tmp / "proxy"
    feed = proxy / MODULE / "@v"
    feed.mkdir(parents=True)
    prefix = "golang/" + MODULE + "/"
    with (
        ZipFile(BytesIO(data)) as source,
        ZipFile(feed / (VERSION + ".zip"), "w") as dest,
    ):
        for name in source.namelist():
            if name.startswith(prefix) and not name.endswith("/"):
                dest.writestr(
                    MODULE + "@" + VERSION + "/" + name[len(prefix) :],
                    source.read(name),
                )
        (feed / (VERSION + ".mod")).write_bytes(source.read(prefix + "go.mod"))
    (feed / (VERSION + ".info")).write_text(json.dumps({"Version": VERSION}))
    mod = tmp / "dbark.mod"
    mod.write_text(Path("go.mod").read_text() + f"\nrequire {MODULE} {VERSION}\n")
    mod.with_suffix(".sum").write_text(
        Path("go.sum").read_text()
        + f"{MODULE} {VERSION} {SUM}\n{MODULE} {VERSION}/go.mod {MOD_SUM}\n"
    )
    # Keep go mod tidy and public builds independent of private source.
    src = Path("internal/target/kbdriver/_gokb.go").resolve()
    overlay = tmp / "overlay.json"
    overlay.write_text(
        json.dumps({"Replace": {str(src.with_name("gokb.go")): str(src)}})
    )
    env = dict(
        os.environ,
        GOKB_ZIP=str(archive),
        GOWORK="off",
        GOFLAGS=f"-modfile={mod} -overlay={overlay}",
    )
    subprocess.run(
        ["go", "mod", "download", MODULE],
        check=True,
        env=dict(env, GOPROXY=proxy.as_uri(), GONOPROXY="none", GONOSUMDB=MODULE),
    )
    return env


if __name__ == "__main__":
    if not os.getenv("GOKB_ZIP") or len(sys.argv) < 2:
        sys.exit(
            "usage: GOKB_ZIP=/path/to/archive.zip python3 scripts/with-gokb.py make build TAGS=kingbasees"
        )
    archive = Path(os.environ["GOKB_ZIP"]).resolve()
    with tempfile.TemporaryDirectory(prefix="dbark-gokb-") as name:
        sys.exit(
            subprocess.run(
                sys.argv[1:], env=stage(Path(name).resolve(), archive), check=False
            ).returncode
        )

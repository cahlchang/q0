"""Exercise the released extension using only Node.js and the Python standard library."""
import hashlib
import json
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import zipfile

from probe import exercise, HERE, TOOLS


def check(folder, archive, metadata):
    with zipfile.ZipFile(archive) as bundle:
        manifest = json.loads(bundle.read("manifest.json"))
        assert manifest == json.loads((HERE / "manifest.json").read_bytes())
        assert manifest["version"] == metadata["version"]
        assert manifest["description"] == metadata["description"]
        assert metadata["name"] == "io.github.cahlchang/q0"
        package, = metadata["packages"]
        assert package["transport"] == {"type": "stdio"} and package["registryType"] == "mcpb"
        assert package["identifier"] == (
            f"https://github.com/cahlchang/q0/releases/download/v{manifest['version']}/q0.mcpb")
        expected = {"manifest.json", "server/launch.cjs", "tools.json", "LICENSE",
                    "THIRD_PARTY.txt", "SECURITY.md", "q0.cdx.json"}
        for osname in ("darwin", "linux", "windows"):
            for arch in ("amd64", "arm64"):
                exe = "q0.exe" if osname == "windows" else "q0"
                expected.add(f"server/{osname}-{arch}/{exe}")
        assert sorted(bundle.namelist()) == sorted(expected)
        assert bundle.read("server/launch.cjs") == (HERE / "launch.cjs").read_bytes()
        assert bundle.read("tools.json") == TOOLS.read_bytes()
        for doc in ("LICENSE", "SECURITY.md", "THIRD_PARTY.txt"):
            assert bundle.read(doc) == (HERE.parent / doc).read_bytes()
        bom = json.loads(bundle.read("q0.cdx.json"))
        binaries = {c["name"]: c["hashes"][0]["content"] for c in bom["components"]
                    if c["type"] == "file"}
        assert binaries == {n: hashlib.sha256(bundle.read(n)).hexdigest() for n in expected
                            if n.startswith("server/")}

        for item in bundle.infolist():
            assert stat.S_ISREG(item.external_attr >> 16)
            assert stat.S_IMODE(item.external_attr >> 16) == (0o755 if item.filename.endswith("/q0") else 0o644)
            dest = Path(bundle.extract(item, folder))
            dest.chmod(stat.S_IMODE(item.external_attr >> 16))
    config = manifest["server"]["mcp_config"]

    def command(root):
        return [config["command"]] + [
            arg.replace("${__dirname}", str(folder)).replace("${user_config.root}", str(root))
            for arg in config["args"]
        ]

    for root in ([], ["."], [str(folder / "missing")], [str(folder / "LICENSE")]):
        failed = subprocess.run(command("")[:-1] + root, timeout=10, capture_output=True)
        assert failed.returncode and failed.stderr and not failed.stdout
    exercise(folder, command, manifest)


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("Run with Python assertions enabled")
    package, server = map(Path, sys.argv[1:])
    meta = json.loads(server.read_bytes())
    assert hashlib.sha256(package.read_bytes()).hexdigest() == meta["packages"][0]["fileSha256"]
    with tempfile.TemporaryDirectory(dir=package.resolve().parent, prefix="test bundle ") as tmp:
        check(Path(tmp), package, meta)
    print("Bundle passed workspace, MCP, partial overlap and replay checks")

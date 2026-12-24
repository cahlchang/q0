"""Exercise the released extension using only Node.js and the Python standard library."""
import hashlib
import json
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import zipfile


def request(i, method, params):
    msg = {"jsonrpc": "2.0", "method": method, "params": params}
    if i:
        msg["id"] = i
    return json.dumps(msg) + "\n"


def check(folder, archive, metadata):
    with zipfile.ZipFile(archive) as bundle:
        manifest = json.loads(bundle.read("manifest.json"))
        assert manifest["version"] == metadata["version"]
        for item in bundle.infolist():
            dest = Path(bundle.extract(item, folder))
            dest.chmod(stat.S_IMODE(item.external_attr >> 16))
    workspace = folder / "sample & user's café"
    workspace.mkdir()
    (workspace / "test.log").write_text("INFO start\nERROR timeout\nINFO done\n")
    (folder / "outside.txt").write_text("outside workspace\n")
    config = manifest["server"]["mcp_config"]
    command = [config["command"]] + [
        arg.replace("${__dirname}", str(folder)).replace("${user_config.root}", str(workspace))
        for arg in config["args"]
    ]
    for root in ([], ["."], [str(folder / "missing")], [str(folder / "outside.txt")]):
        failed = subprocess.run(command[:-1] + root, timeout=10, capture_output=True)
        assert failed.returncode and failed.stderr and not failed.stdout
    with subprocess.Popen(command, cwd=folder, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          text=True, encoding="utf-8") as process:
        def send(msg, i):
            process.stdin.write(msg)
            process.stdin.flush()
            result = json.loads(process.stdout.readline())
            assert result.get("id") == i and "result" in result, result
            return result["result"]

        hello = {"protocolVersion": "2025-06-18", "capabilities": {},
                 "clientInfo": {"name": "test", "version": "1"}}
        info = send(request(1, "initialize", hello), 1)
        assert info["serverInfo"]["version"] == metadata["version"]
        ready = request(None, "notifications/initialized", {})
        tools = send(ready + request(2, "tools/list", {}), 2)["tools"]
        assert {t["name"] for t in tools} == {"log_query", "log_inspect"}

        def query(i, **args):
            data = {"name": "log_query", "arguments": {"paths": ["test.log"], **args}}
            return send(request(i, "tools/call", data), i)

        assert "ERROR timeout" in query(3, lines="1:2")["content"][0]["text"]
        assert query(4, lines="2:3")["content"][0]["text"].strip() == "seen 2\n3:INFO done"
        assert "ERROR timeout" in query(5, lines="2:3", again=True)["content"][0]["text"]
        assert query(6, paths=["../outside.txt"], lines="1:1").get("isError")
        process.stdin.close()
        assert process.wait(timeout=10) == 0
    assert (workspace / ".logsql/state.sqlite3").is_file()
    assert not (folder / ".logsql").exists()


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("Run with Python assertions enabled")
    package, server = map(Path, sys.argv[1:])
    meta = json.loads(server.read_bytes())
    assert hashlib.sha256(package.read_bytes()).hexdigest() == meta["packages"][0]["fileSha256"]
    with tempfile.TemporaryDirectory(dir=package.resolve().parent, prefix="test bundle ") as tmp:
        check(Path(tmp), package, meta)
    print("Bundle passed workspace, MCP, partial overlap and replay checks")

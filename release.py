"""Build q0 archives and both package-manager definitions from the same files."""
from pathlib import Path
import argparse
import gzip
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import tarfile
import urllib.request
import zipfile

ROOT = Path(__file__).resolve().parent
OUT = ROOT / "dist"
CACHE = Path(os.environ.get("Q0_BUILD_CACHE", OUT / "cache"))
VERSION = "2.1.1"
PROJECT = "https://github.com/cahlchang/q0"
URL = f"{PROJECT}/releases/download/v{VERSION}"
ENGINE = "b13000"
SHA = {
    "macos-arm64": "45beee869ac4b17626406e58dfc8bc94935aabe34551b235fd1fbf3f67e6fca2",
    "macos-x64": "bfb6da6661087f965e53f23b3de8819f4a0bc64e4181c18da30160a2cad8af6e",
    "ubuntu-arm64": "73e2bfccacd7c951a93fb56d5d068c8600710b2347c72c47556414d849de1a5a",
    "ubuntu-x64": "a36d4c8c7e7cd80f6bef6d99289a6141d5adc6810c3854eaf3e0fe193179ed7a",
    "win-cpu-arm64": "e32daca654e0ef4e75fa2de152b500c510a228a95481b6a03fb9c68529b78620",
    "win-cpu-x64": "1aede794052099e77726f36176073ed263c1dd266462ca65d677483db0d59555"
}


def digest(data):
    return hashlib.sha256(data).hexdigest()


def runtime(target):
    suffix = ".zip" if target.startswith("win") else ".tar.gz"
    name = f"llama-{ENGINE}-bin-{target}{suffix}"
    path = CACHE / name
    if not path.is_file():
        url = f"https://github.com/ggml-org/llama.cpp/releases/download/{ENGINE}/{name}"
        with urllib.request.urlopen(url, timeout=120) as response:
            data = response.read()
        if digest(data) != SHA[target]:
            raise ValueError(f"bad download for {name}")
        path.write_bytes(data)
    data = path.read_bytes()
    if digest(data) != SHA[target]:
        raise ValueError(f"invalid cached runtime {path}")
    if suffix == ".zip":
        with zipfile.ZipFile(io.BytesIO(data)) as archive:
            for n in archive.namelist():
                if "/" in n or "\\" in n:
                    continue
                if n in {"llama-completion.exe", "llama-completion-impl.dll", "llama-common.dll",
                         "mtmd.dll", "llama.dll", "libomp.dll", "LICENSE-LLVM-OpenMP",
                         "ggml.dll", "ggml-base.dll"} or re.fullmatch("ggml-cpu[-.a-z0-9]*[.]dll", n):
                    yield n, archive.read(n), ""
    else:
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
            for member in archive:
                n = Path(member.name).name
                if not (n in {"llama-completion", "LICENSE"} or re.match(
                        r"lib(ggml|llama|mtmd).*\.(dylib|so)(\.\d+)*$", n)):
                    continue
                # Both Mac executables link this dylib at load time, even on CPU.
                # The RPC server is a separate executable and is never packaged.
                if "-rpc" in n and not target.startswith("macos-"):
                    continue
                if "-impl" in n and "-completion-impl" not in n:
                    continue
                if member.issym():
                    link = member.linkname
                    if Path(link).name != link or not link.startswith("lib"):
                        raise ValueError("invalid library link")
                    yield n, b"", link
                elif member.isfile():
                    yield n, archive.extractfile(member).read(), ""


def package(target):
    platform, arch = target.split("-")
    system = {"win-cpu": "windows", "macos": "darwin", "ubuntu": "linux"}
    osname = next(k for k, v in system.items() if v == platform)
    engine = osname + "-" + ("x64" if arch == "amd64" else arch)
    win = platform == "windows"
    exe = "q0.exe" if win else "q0"
    binary = CACHE / f"{target}-{exe}"
    env = dict(os.environ, CGO_ENABLED="0", GOOS=platform, GOARCH=arch, GOWORK="off", GOFLAGS="")
    subprocess.run(["go", "build", "-p", "6", "-mod=readonly", "-trimpath", "-buildvcs=false",
                    "-ldflags=-s -w", "-o", str(binary), "."], cwd=ROOT, env=env, check=True)
    files = {exe: (binary.read_bytes(), "")}
    for n in ["LICENSE", "THIRD_PARTY.txt", "README.md", "CONTRIBUTING.md", "SECURITY.md",
              "examples/checkout.logfmt", "examples/retry.py", "examples/measure.py",
              "examples/agent.py", "bundle/tools.json", "bundle/probe.py", "bundle/manifest.json"]:
        files[n] = ((ROOT / n).read_bytes().replace(b"\r\n", b"\n"), "")
    for n, data, link in runtime(engine):
        if f"q0-runtime/{n}" in files:
            raise ValueError(f"duplicate runtime member {n}")
        files[f"q0-runtime/{n}"] = data, link
    if "q0-runtime/llama-completion" + (".exe" if win else "") not in files:
        raise ValueError("engine missing")
    if platform == "darwin" and "q0-runtime/libggml-rpc.1.dylib" not in files:
        raise ValueError("missing macOS link dependency")
    for data, link in files.values():
        if link and "q0-runtime/" + link not in files:
            raise ValueError(f"dangling library {link}")
    name = "q0-" + target + (".zip" if win else ".tar.gz")
    path = OUT / name
    if win:
        with zipfile.ZipFile(path, "w") as z:
            for n, (data, _) in sorted(files.items()):
                info = zipfile.ZipInfo(n)
                info.create_system = 3
                z.writestr(info, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)
    else:
        with path.open("wb") as raw, gzip.GzipFile(fileobj=raw, mode="wb", filename="",
                                                    mtime=0, compresslevel=6) as gz, tarfile.open(
                mode="w|", fileobj=gz, format=tarfile.USTAR_FORMAT) as t:
            for n, (data, link) in sorted(files.items()):
                info = tarfile.TarInfo(n)
                info.mode = 0o755 if n == exe or n.startswith("q0-runtime/") else 0o644
                if link:
                    info.type = tarfile.SYMTYPE
                    info.linkname = link
                info.size = len(data)
                t.addfile(info, io.BytesIO(data))
    print(name, len(files), flush=True)
    return name, digest(path.read_bytes())


def inventory(files):
    """CycloneDX inventory of the actual MCPB executables and linked Go modules."""
    modules = {}
    components = []
    notices = (ROOT / "THIRD_PARTY.txt").read_text(encoding="utf-8")
    for member, path in sorted(files.items()):
        if not member.startswith("server/"):
            continue
        components.append({"type": "file", "name": member,
                           "hashes": [{"alg": "SHA-256", "content": digest(path.read_bytes())}]})
        if member == "server/launch.cjs":
            continue
        info = json.loads(subprocess.check_output(["go", "version", "-m", "-json", str(path)]))
        settings = {s["Key"]: s["Value"] for s in info["Settings"]}
        target = settings["GOOS"] + "-" + settings["GOARCH"]
        if (info["Path"] != "github.com/cahlchang/q0" or target != member.split("/")[1]
                or settings["CGO_ENABLED"] != "0" or settings["-trimpath"] != "true"):
            raise ValueError(f"unexpected Go build for {member}")
        modules["stdlib"] = {"type": "library", "name": "stdlib", "version": info["GoVersion"]}
        for dep in info["Deps"]:
            module, version = dep["Path"], dep["Version"]
            if ("Replace" in dep or f"---- {module}@{version} ----" not in notices
                    or not dep["Sum"].startswith("h1:")):
                raise ValueError(f"verify dependency and notice: {module}@{version}")
            component = {"type": "library", "name": module, "version": version,
                         "purl": f"pkg:golang/{module}@{version}",
                         "properties": [{"name": "go:sum", "value": dep["Sum"]}]}
            if modules.setdefault(module, component) != component:
                raise ValueError(f"inconsistent module {module}")
    return {"$schema": "http://cyclonedx.org/schema/bom-1.6.schema.json",
            "bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
            "metadata": {"component": {"type": "application", "name": "q0.mcpb",
                                       "version": VERSION, "licenses": [{"license": {"id": "MIT"}}]}},
            "components": components + [modules[k] for k in sorted(modules)]}


def bundle(targets):
    name = "q0.mcpb"
    manifest = json.loads((ROOT / "bundle/manifest.json").read_text(encoding="utf-8"))
    if manifest["version"] != VERSION:
        raise ValueError("bundle version differs from release")
    files = {"manifest.json": ROOT / "bundle/manifest.json", "server/launch.cjs": ROOT / "bundle/launch.cjs",
             "tools.json": ROOT / "bundle/tools.json", "SECURITY.md": ROOT / "SECURITY.md",
             "LICENSE": ROOT / "LICENSE", "THIRD_PARTY.txt": ROOT / "THIRD_PARTY.txt"}
    for target in targets:
        exe = "q0.exe" if target.startswith("windows-") else "q0"
        files[f"server/{target}/{exe}"] = CACHE / f"{target}-{exe}"
    bom = inventory(files)
    files["q0.cdx.json"] = OUT / "q0.cdx.json"
    files["q0.cdx.json"].write_bytes((json.dumps(bom, indent=2) + "\n").encode())
    with zipfile.ZipFile(OUT / name, "w") as z:
        for member, path in sorted(files.items()):
            info = zipfile.ZipInfo(member)
            info.create_system = 3
            info.external_attr = (0o100755 if path.name.endswith("-q0") else 0o100644) << 16
            z.writestr(info, path.read_bytes(), compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)
    sha = digest((OUT / name).read_bytes())
    server = {
        "$schema": "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json",
        "name": "io.github.cahlchang/q0",
        "title": "q0",
        "description": manifest["description"],
        "version": VERSION,
        "websiteUrl": PROJECT + "#mcp",
        "repository": {"url": PROJECT, "source": "github"},
        "packages": [{
            "registryType": "mcpb",
            "identifier": f"{URL}/{name}",
            "fileSha256": sha,
            "transport": {"type": "stdio"},
        }],
    }
    (OUT / "server.json").write_bytes((json.dumps(server, indent=2) + "\n").encode())
    return name, sha


def definitions(assets):
    formula = [
        'class Q0 < Formula',
        '  desc "Query log files with SQLite and summarize changes locally"',
        f'  homepage "{PROJECT}"',
        f'  version "{VERSION}"',
        '  license "MIT"',
    ]
    for platform, os_block in [("darwin", "macos"), ("linux", "linux")]:
        formula.extend(["", f"  on_{os_block} do"])
        for arch, cpu in [("arm64", "arm"), ("amd64", "intel")]:
            name, sha = assets[platform + "-" + arch]
            formula.extend([f"    on_{cpu} do", f'      url "{URL}/{name}"',
                            f'      sha256 "{sha}"', "    end"])
        formula.append("  end")
    formula.extend(["", "  def install", '    libexec.install "q0", "q0-runtime"',
                    '    bin.install_symlink libexec/"q0"', '    doc.install "THIRD_PARTY.txt"',
                    "  end", "", "  test do", '    assert_equal version.to_s, shell_output("#{bin}/q0 version").strip',
                    '    (testpath/"events.log").write "INFO start\\nERROR timeout\\n"',
                    '    assert_equal "1", shell_output("#{bin}/q0 -c ERROR events.log").strip',
                    '    assert_predicate libexec/"q0-runtime/llama-completion", :executable?',
                    "  end", "end", ""])
    (OUT / "Formula").mkdir(exist_ok=True)
    (OUT / "Formula/q0.rb").write_bytes("\n".join(formula).encode())
    common = f"PackageIdentifier: cahlchang.q0\nPackageVersion: {VERSION}\n"
    metadata = f"""PackageLocale: en-US
Publisher: cahlchang
PackageName: q0
PublisherUrl: https://github.com/cahlchang
PublisherSupportUrl: {PROJECT}/issues
License: MIT
LicenseUrl: {PROJECT}/blob/v{VERSION}/LICENSE
PackageUrl: {PROJECT}
ShortDescription: Query local logs with SQLite and track changes from the CLI or an MCP server.
Tags:
  - cli
  - log-analysis
  - log-parser
  - mcp
  - sqlite
ReleaseNotesUrl: {PROJECT}/releases/tag/v{VERSION}
"""
    manifest = """InstallerType: zip
NestedInstallerType: portable
NestedInstallerFiles:
  - RelativeFilePath: q0.exe
    PortableCommandAlias: q0
Commands:
  - q0
Installers:
"""
    for arch, machine in [("amd64", "x64"), ("arm64", "arm64")]:
        name, sha = assets["windows-" + arch]
        manifest += f"  - Architecture: {machine}\n    InstallerUrl: {URL}/{name}\n    InstallerSha256: {sha.upper()}\n"
    documents = [
        ("cahlchang.q0.yaml", "version", "DefaultLocale: en-US\n"),
        ("cahlchang.q0.installer.yaml", "installer", manifest),
        ("cahlchang.q0.locale.en-US.yaml", "defaultLocale", metadata),
    ]
    (OUT / "winget").mkdir(exist_ok=True)
    with zipfile.ZipFile(OUT / "q0-winget.zip", "w") as z:
        for filename, kind, fields in documents:
            schema = f"https://aka.ms/winget-manifest.{kind}.1.28.0.schema.json"
            header = f"# yaml-language-server: $schema={schema}\n"
            data = (header + common + fields + f"ManifestType: {kind}\nManifestVersion: 1.28.0\n").encode()
            (OUT / "winget" / filename).write_bytes(data)
            info = zipfile.ZipInfo(filename)
            info.create_system = 3
            z.writestr(info, data)
    entries = list(assets.values()) + [("q0-winget.zip", digest((OUT / "q0-winget.zip").read_bytes())),
                                      bundle(assets), ("q0.cdx.json", digest((OUT / "q0.cdx.json").read_bytes()))]
    (OUT / "SHA256SUMS").write_bytes("".join(f"{v}  {k}\n" for k, v in entries).encode())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--update-metadata", action="store_true",
                        help="copy staged manifests into the source tree for a new release")
    options = parser.parse_args()
    if options.update_metadata and json.loads((ROOT / "server.json").read_bytes())["version"] == VERSION:
        parser.error("select a new version before replacing published metadata")
    if f'const version = "{VERSION}"' not in (ROOT / "main.go").read_text(encoding="utf-8").splitlines():
        parser.error("binary version differs from release")
    subprocess.run(["go", "mod", "verify"], cwd=ROOT, check=True, env=dict(os.environ, GOWORK="off"))
    OUT.mkdir(exist_ok=True)
    CACHE.mkdir(parents=True, exist_ok=True)
    targets = [p + "-" + a for p in ["windows", "darwin", "linux"] for a in ["amd64", "arm64"]]
    definitions({target: package(target) for target in targets})
    if options.update_metadata:
        for path in ["server.json", "Formula/q0.rb", "winget/cahlchang.q0.yaml",
                     "winget/cahlchang.q0.installer.yaml", "winget/cahlchang.q0.locale.en-US.yaml"]:
            shutil.copyfile(OUT / path, ROOT / path)

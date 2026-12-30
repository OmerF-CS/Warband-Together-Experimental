"""Validate and optionally package an unpublished Workshop-layout candidate."""
import argparse
from collections import Counter
from datetime import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import make_languages

GAME_LANGUAGES = make_languages.LANGUAGES

ROOT = Path(__file__).resolve().parents[1]
WARBAND = Path(os.environ.get("WARBAND_DIR", ROOT.parent)).resolve()
MODULE = ROOT / "module_system"


def python27():
    options = [os.environ.get("PYTHON27"),
               str(Path.home() / "AppData/Local/Programs/Python/Python27/python.exe"),
               shutil.which("python2")]
    for candidate in filter(None, options):
        if Path(candidate).is_file():
            result = subprocess.run([candidate, "--version"], capture_output=True, text=True)
            if (result.stdout + result.stderr).startswith("Python 2.7."):
                return candidate
    raise RuntimeError("Set PYTHON27 to the installed Python 2.7 executable.")


def run(args, **kwargs):
    print("+", subprocess.list2cmdline([str(arg) for arg in args]), flush=True)
    subprocess.run(args, check=True, **kwargs)


def python_test(name, *args):
    run([sys.executable, "-B", ROOT / "tools" / name, *args], cwd=ROOT)


def go_validation(stage=None):
    source = ROOT / "golauncher"
    env = dict(os.environ, GOTOOLCHAIN="local", GOPROXY="off", GOSUMDB="off")
    run(["go", "test", "-vet=off", "./..."], env=env, cwd=source)
    run(["go", "vet", "-unsafeptr=false", "./..."], env=env, cwd=source)
    if stage:
        run(["go", "build", "-trimpath", "-ldflags=-H=windowsgui",
             "-o", stage / "CoopCampaignXLauncher.exe", "."], env=env, cwd=source)


def checksums(root, include):
    return {f.relative_to(root).as_posix(): hashlib.sha256(f.read_bytes()).hexdigest()
            for f in sorted(root.rglob("*")) if f.is_file() and include(f)}


def build(stage, compiler, prepare=None, variable_seed=None):
    if (ROOT / "build").resolve() not in stage.resolve().parents:
        raise RuntimeError("Build outside private staging directory")
    scratch = stage / "module_system"
    output = stage / "module"
    scratch.mkdir()
    output.mkdir()
    for file in MODULE.iterdir():
        if file.is_file() and file.suffix in (".bat", ".py", ".txt"):
            shutil.copyfile(file, scratch / file.name)
    # Maintain the global-variable indexes of the actual upgrade target.
    seed = variable_seed or (MODULE / "variables.txt")
    if not seed.is_file():
        raise RuntimeError("Missing variable seed")
    if variable_seed:
        shutil.copyfile(seed, scratch / "variables.txt")
    seed_contents = (scratch / "variables.txt").read_bytes()
    (scratch / "module_info.py").write_text(
        'export_dir = "%s/"\n' % output.as_posix(), encoding="ascii")
    if prepare:
        prepare(scratch)
    env = dict(os.environ, PYTHON27=compiler, PYTHONDONTWRITEBYTECODE="1")
    log = stage / "module-build.log"
    with log.open("wb") as result:
        run(["cmd.exe", "/c", "build_module.bat", "--no-pause"],
            cwd=scratch, env=env, stdout=result, stderr=subprocess.STDOUT)
    lines = log.read_text(encoding="utf-8", errors="replace").splitlines()
    errors = [line for line in lines if re.match(r"^(?:error|traceback)", line, re.I)]
    if errors or "[COOP] Full module build succeeded." not in lines:
        raise RuntimeError(f"Module build errors in {log}: {errors[:10]}")
    warnings = Counter(line for line in lines if line.startswith("WARNING:"))
    print(f"Module build complete: {sum(warnings.values())} warnings. See {log}")
    old_vars = seed_contents.splitlines()
    new_vars = (output / "variables.txt").read_bytes().splitlines()
    if new_vars[:len(old_vars)] != old_vars:
        raise RuntimeError("Existing variable indexes changed.")
    for name in ("ID_parties.py", "ID_troops.py", "ID_factions.py"):
        before = (MODULE / name).read_text(encoding="utf-8").splitlines()
        after = (scratch / name).read_text(encoding="utf-8").splitlines()
        if before != after:
            raise RuntimeError(f"Check changed entity IDs in {scratch / name}")
    shutil.copytree(ROOT / "module_files", output, dirs_exist_ok=True,
                    ignore=shutil.ignore_patterns("*.yedek_*", "*.bak", "__pycache__"))
    native = WARBAND / "Modules/Native"
    if not (native / "map.txt").is_file():
        native = next((d / "Modules/Native" for d in Path(__file__).resolve().parents if (d / "Modules/Native/map.txt").is_file()), native)
    shutil.copyfile(native / "map.txt", output / "map.txt")
    return output, hashlib.sha256(seed_contents).hexdigest()


def compatibility_id(files):
    names = sorted(name for name in files if ("/" not in name and name.endswith(".txt") and name not in ("tag_uses.txt", "variable_uses.txt"))
                   or name in ("module.ini", "module_config.ini", "lua/main.lua", "lua/coop/battle_ipc.lua", "lua/coop/text.lua"))
    return hashlib.sha256("".join(f"{name}\n{files[name]}\n" for name in names).encode("ascii")).hexdigest()


def archive(output, stage, inputs, seed_hash):
    protocol = re.search(r"^coop_protocol_version\s*=\s*(\d+)",
                         (MODULE / "module_coop_constants.py").read_text(encoding="utf-8"), re.M)
    steam = (ROOT / "golauncher/steam.go").read_text(encoding="utf-8")
    go_code = (ROOT / "golauncher/files.go").read_text(encoding="utf-8")
    go_protocol = re.search(r'protocolVersion\s*=\s*(\d+)', go_code)
    if not go_protocol or not protocol or go_protocol[1] != protocol[1] or not re.search(r'versionTag\s*=\s*"x1"', steam):
        raise RuntimeError("Expected X1 lobby and protocol 66.")
    payload = checksums(output, lambda f: f.name not in {"build-manifest.json", "tag_uses.txt", "variable_uses.txt"})
    validate_layout(output, payload)
    manifest = {"channel": "experimental", "protocol": int(protocol[1]), "source_sha256": inputs,
                "variable_seed_sha256": seed_hash, "files": payload, "compatibility_id": compatibility_id(payload)}
    manifest_path = output / "build-manifest.json"
    manifest_path.write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    target = stage / "WarbandTogether-Experimental-X1.zip"
    with zipfile.ZipFile(target, "w", zipfile.ZIP_DEFLATED) as package:
        for name in sorted([*payload, manifest_path.name]):
            package.writestr(zipfile.ZipInfo(name), (output / name).read_bytes(), zipfile.ZIP_DEFLATED)
    with zipfile.ZipFile(target) as package:
        if sorted(package.namelist()) != sorted([*payload, manifest_path.name]):
            raise RuntimeError("Workshop ZIP contents differ from the build manifest.")
        if json.loads(package.read(manifest_path.name)) != manifest:
            raise RuntimeError("Workshop ZIP manifest differs from staged manifest.")
        for name, expected in payload.items():
            if hashlib.sha256(package.read(name)).hexdigest() != expected:
                raise RuntimeError(f"Workshop ZIP payload mismatch: {name}")
    print(f"Verified unpublished Workshop candidate: {target}")


def validate_layout(output, payload):
    save_version = re.search(r"(?m)^const campaignSaveVersion = (\d+)$",
                             (ROOT / "golauncher/files.go").read_text(encoding="utf-8"))
    ini = (output / "module.ini").read_text(encoding="utf-8")
    for key in ("module_version", "compatible_savegame_module_version"):
        versions = re.findall(rf"(?m)^[ \t]*{key}[ \t]*=[ \t]*(\d+)[ \t]*(?:#[^\n]*)?$", ini)
        if not save_version or versions != [save_version[1]]:
            raise RuntimeError(f"Launcher and module save versions differ: {key}")
    required = {"CoopCampaignXLauncher.exe", "mission_templates.txt", "module.ini", "module_config.ini",
                "scripts.txt", "variables.txt", "map.txt", "lua/main.lua", "lua/coop/battle_ipc.lua", "lua/coop/text.lua",
                "server/campaign.txt", "server/server_config.ini", "server/battle_0.txt",
                "server/battle_config_0.ini", "server/migrations/001_v17_fsm_txlog.sql",
                "languages/tr/game_menus.csv", "languages/tr/quick_strings.csv", "languages/tr/strings.csv",
                *(f"languages/{code}/z_coop.csv" for code in GAME_LANGUAGES)}
    if missing := required.difference(payload):
        raise RuntimeError(f"Workshop payload is missing expected files: {sorted(missing)}")
    for name in payload:
        path = Path(name)
        if (".yedek_" in path.name.lower() or path.name.lower().startswith(("test_", "launcher_settings"))
                or path.suffix.lower() in {".bak", ".sav", ".log", ".db", ".sqlite", ".sqlite3", ".db-wal", ".db-shm"}):
            raise RuntimeError(f"Private, backup or test artifact in Workshop payload: {name}")
        if name.startswith("server/") and path.suffix == ".txt":
            for line in (output / name).read_text(encoding="utf-8").splitlines():
                parts = line.split()
                if parts and parts[0] in {"set_pass", "set_pass_admin", "set_server_password"}:
                    if parts[1:] not in ([], ["DEGISTIR"]):
                        raise RuntimeError(f"Non-placeholder server credential in {name}")
    if any(tag in (output / "quick_strings.txt").read_bytes() for tag in (b"FRAME-PROBE", b"X1-PROBE", b"COOP-RUNTIME")):
        raise RuntimeError("Test-only frame instrumentation in Workshop payload.")
    validate_localizations(output)


def validate_localizations(output):
    locales = json.loads((ROOT / "golauncher/ui/strings.json").read_text(encoding="utf-8"))
    english = locales["en"]
    variables = re.compile(r"\{[^{}]+\}")
    for language, entries in locales.items():
        if entries.keys() != english.keys() or any(
            sorted(variables.findall(text)) != sorted(variables.findall(english[key]))
            for key, text in entries.items()
        ):
            raise RuntimeError(f"Launcher localization keys or placeholders differ in {language}.")

    compiled = {}
    for line in (output / "quick_strings.txt").read_text(encoding="utf-8").splitlines()[1:]:
        fields = line.split(None, 1)
        if len(fields) == 2:
            compiled[fields[0]] = fields[1]
    register = re.compile(r"\{((?:reg|s)\d+)(?=[}?])")
    for filename in ("game_menus.csv", "quick_strings.csv"):
        keys = set()
        for line in (output / "languages/tr" / filename).read_text(encoding="utf-8-sig").splitlines():
            if "|" not in line:
                continue
            key, translation = line.split("|", 1)
            if key in keys:
                raise RuntimeError(f"Duplicate Turkish localization key in {filename}: {key}")
            keys.add(key)
            if filename == "quick_strings.csv" and (key not in compiled or
                    set(register.findall(translation)) - set(register.findall(compiled[key]))):
                raise RuntimeError(f"Turkish quick string has an unknown key or register: {key}")


    english = make_languages.built(str(output))
    texts = {key: text for lines in english.values() for key, text in lines.items()}
    for language in GAME_LANGUAGES:
        rows = [line.split("|", 1) for line in (output / "languages" / language / "z_coop.csv").read_text(encoding="utf-8").splitlines()]
        if len(rows) < 700 or len(rows) != len({key for key, _ in rows}):
            raise RuntimeError(f"Too few or double lines: {language}")
        for key, text in rows:
            if key not in texts or make_languages.registers(text) - make_languages.registers(texts[key]) - (make_languages.SPEAKER if key.startswith("str_coop_dt_") else set()) or text.count("{") != text.count("}"):
                raise RuntimeError(f"Unknown key or register in {language}: {key}")


def source_hashes():
    files = {}
    for directory in ("module_system", "module_files", "golauncher", "tools"):
        root = ROOT / directory
        files.update({f"{directory}/{p}": digest for p, digest in
                      checksums(root, lambda f: f.suffix not in (".pyc", ".bak", ".exe", ".log")
                                and "__pycache__" not in f.parts).items()})
    return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("fast", "lua", "go", "network", "performance", "compile",
                                         "runtime", "recovery", "all"), nargs="?", default="fast")
    parser.add_argument("--module-dir", type=Path, help="existing manifested build input for runtime or performance")
    parser.add_argument("--rounds", type=int, choices=range(1, 21), default=3)
    parser.add_argument("--with-runtime", action="store_true", help="run the isolated WSE2 smoke after packaging with all")
    args = parser.parse_args()
    if args.mode == "lua":
        python_test("test_coop_ipc.py")
        return
    if args.mode == "go":
        go_validation()
        return
    if args.mode == "network":
        env = dict(os.environ, GOTOOLCHAIN="local", GOPROXY="off", GOSUMDB="off")
        run(["go", "test", "-count=1", "-vet=off", "-v", "-run", "TestTunnelSyntheticNetwork$"],
            env=env, cwd=ROOT / "golauncher")
        return
    if args.mode == "recovery":
        python_test("test_coop_native_recovery.py")
        return
    if args.mode in ("runtime", "performance"):
        if not args.module_dir:
            parser.error(f"{args.mode} requires --module-dir pointing to a manifested module")
        if args.mode == "runtime":
            python_test("run_coop_runtime.py", str(args.module_dir), "--rounds", str(args.rounds))
        else:
            python_test("measure_wse_workers.py", str(args.module_dir))
        return
    compiler = python27()
    run([compiler, "-B", ROOT / "tools/test_coop_phase_ab.py"], cwd=ROOT)
    python_test("test_coop_ipc.py")
    if args.mode == "fast":
        go_validation()
        return
    stage = ROOT / "build" / ("release-" + datetime.now().strftime("%Y%m%d-%H%M%S-%f"))
    stage.mkdir(parents=True)
    print(f"Staging at {stage}", flush=True)
    inputs = source_hashes()
    output, seed_hash = build(stage, compiler)
    python_test("run_coop_tests.py", "--module-dir", str(output))
    go_validation(output)
    if inputs != source_hashes():
        raise RuntimeError("Source changed during validation; build another candidate.")
    if args.mode == "all":
        archive(output, stage, inputs, seed_hash)
        run(["go", "test", "-count=1", "-run", "^TestX1StagedInstallation$", "."],
            env=dict(os.environ, X1_STAGED_MODULE=str(output), GOTOOLCHAIN="local", GOPROXY="off"),
            cwd=ROOT / "golauncher")
        if args.with_runtime:
            python_test("run_coop_runtime.py", str(output), "--rounds", str(args.rounds))
    print("Live multiplayer and legacy save acceptance are separate release gates.")


if __name__ == "__main__":
    main()

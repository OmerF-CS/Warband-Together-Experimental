"""Single-use X1 tavern fixture. Run via TestInnLab, never on a live world."""
import argparse
from contextlib import ExitStack, closing
import json
import os
from pathlib import Path
import queue
import re
import secrets
import shutil
import sqlite3
import sys
import tempfile
import threading
import time

from run_coop_runtime import launch, sample_process, stage_runtime, unused_port, verify_module, wait_for
from test_coop_ipc import LuaIPC, SOURCE
from test_coop_native_recovery import prepare, fixture_save_version
from validate_release import ROOT, build, python27

BUILD = ROOT / "build"
FIXTURE = BUILD / "inn-fixture"
DB = "coop_battle_ipc.db"
INI = "coop battle 1.ini"
# Only a fresh, empty town_6_tavern fixture in slot 1. No player data or results.
STATIC = {"scene slot": 1, "battle id": 60200, "generation": 1, "scene id": 103,
          "skind": 2, "mode": 1, "num parties": 1}
NONCE = r"[a-f0-9]{32}"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def ticket(nonce, world):
    require(re.fullmatch(NONCE, nonce) and 0 < world <= 2147483647, "Bad session identity")
    return f"{nonce} {world} 1 60200 1 103 2"


def parse_start(frame, nonce):
    match = re.fullmatch(r"START ([a-f0-9]{32}) ([1-9][0-9]{0,9}) 1 60200 1 103 2", frame)
    require(match and match[1] == nonce, "Unexpected START")
    world = int(match[2])
    return world, ticket(nonce, world)


def emit(frame):
    print("INN>" + frame, flush=True)


def receive(timeout, heartbeat=None):
    messages = queue.Queue()
    threading.Thread(target=lambda: messages.put(sys.stdin.buffer.raw.readline(192)), daemon=True).start()
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            line = messages.get(timeout=0.25)
            if not line:
                raise EOFError("Inn link closed")
            require(line.endswith(b"\n"), "Oversized frame")
            return line.removesuffix(b"\n").removesuffix(b"\r").decode("ascii")
        except queue.Empty:
            if heartbeat:
                heartbeat()
    raise TimeoutError("Inn peer timeout")


def check_frame(frame, verb, identity):
    require(frame == f"{verb} {identity}", f"Expected matching {verb}")


def query(path, sql):
    if not path.exists():
        return None
    with closing(sqlite3.connect(path, timeout=1)) as db:
        if not db.execute("SELECT 1 FROM sqlite_master WHERE name='slots'").fetchone():
            return None
        return db.execute(sql).fetchone()


def free(db):
    return query(db, "SELECT state,idle,busy FROM slots WHERE slot=1") == (0, 1, 0)


def ipc_call(ipc, call):
    require(ipc.evaluate("return ipc." + call) == (1,), "IPC failed " + call)


def elapsed(start):
    return round((time.perf_counter() - start) * 1000, 1)


def guest(stack, runtime, name, module, storage, result):
    port = unused_port(45000)
    scene = launch(stack, runtime, name, module / "server", "mb_warband_wse2_dedicated_x64.exe",
                   port, index=1)
    db = storage / DB
    wait_for(lambda: free(db), 55, "Scene failed to warm")
    proxy = stack.enter_context(closing(LuaIPC(db)))
    ipc_call(proxy, "campaign_init()")
    nonce = secrets.token_hex(16)
    emit("WARM " + nonce)
    world, identity = parse_start(receive(100), nonce)
    ipc_call(proxy, f"campaign_reserve(1,60200,{world})")
    tmp = storage / (INI + ".tmp")
    fields = {**STATIC, "world id": world, "npc n": 0}
    tmp.write_text("".join(f"{key}={value}\n" for key, value in fields.items()), encoding="ascii")
    tmp.replace(storage / INI)
    cpu0, _, _ = sample_process(scene)
    start = time.perf_counter()
    ipc_call(proxy, "campaign_send_start(1,60200,1)")

    def event(command):
        item = proxy.evaluate("return ipc.campaign_poll()")
        if item[0] == 0:
            return None
        require(item[:3] == (command, 1, 60200) and item[4] == 1 and item[5] > 0,
                f"Unexpected scene event {item}")
        return item[5]

    ready = wait_for(lambda: event(5), 20, "No native READY")
    result["scene_start_to_ready_ms"] = elapsed(start)
    cpu, ws, peak = sample_process(scene)
    result.update(scene_cpu_ms=round(cpu - cpu0, 1), working_set_bytes=ws, peak_bytes=peak)
    log = runtime / "Logs/battle_0.txt.log"
    require("Starting map town_6_tavern in mode coop_battle" in log.read_text("utf-8", errors="replace"),
            "Wrong scene")
    ipc_call(proxy, f"campaign_ack({ready},1,60200,1)")
    emit(f"PORT {port}")  # local parent only
    emit("READY " + identity)
    try:
        check_frame(receive(20), "STOP", identity)
    except EOFError:
        if os.getenv("X1_INN_ROLE") != "drop":
            raise
        result["link_lost"] = True
        return
    finally:
        ipc_call(proxy, f"campaign_recover(1,60200,1,{world})")
        crash = wait_for(lambda: event(4), 10, "No cancellation")
        ipc_call(proxy, f"campaign_ack({crash},1,60200,1)")
        wait_for(lambda: free(db), 25, "Guest not reusable")
        result["released"] = True
    emit("CLOSED " + identity)
    check_frame(receive(30), "ACK", identity)


def host(stack, runtime, name, module, storage, result):
    campaign = launch(stack, runtime, name, module / "server",
                      "mb_warband_wse2_dedicated_campaign_x64.exe", unused_port(43000))
    warm = re.fullmatch("WARM (" + NONCE + ")", receive(100))
    require(warm, "No guest")
    db = storage / DB
    proxy = stack.enter_context(closing(LuaIPC(db)))
    ipc_call(proxy, "battle_init(1)")
    ipc_call(proxy, "battle_idle(497)")

    def started():
        item = proxy.evaluate("return ipc.battle_poll()")
        if item[0] == 0:
            return False
        require(item[:2] == (1, 60200) and item[4:] == (1, 1), f"Unexpected START {item}")
        return True

    def heartbeat():
        require(proxy.evaluate("return ipc.battle_poll()")[0] == 0, "Host revoked lease")

    wait_for(started, 45, "No campaign START")
    fields = dict(line.split("=", 1) for line in (storage / INI).read_text("ascii").splitlines())
    require(all(fields.get(k) == str(v) for k, v in STATIC.items()), "Unexpected fixture")
    world = int(fields["world id"])
    identity = ticket(warm[1], world)
    active = "SELECT state,world_id,battle_id,generation FROM slots WHERE slot=1"
    cpu0, _, _ = sample_process(campaign)
    start = time.perf_counter()
    emit("START " + identity)
    try:
        check_frame(receive(24, heartbeat), "READY", identity)
        result["host_start_to_ready_ms"] = elapsed(start)
        result["campaign_cpu_ms"] = round(sample_process(campaign)[0] - cpu0, 1)
        require(query(db, active) == (2, world, 60200, 1), "Stale lease")
        ipc_call(proxy, "battle_send_ready(60200,1)")
        wait_for(lambda: query(db, "SELECT count(*) FROM events WHERE target='campaign' AND cmd=5") == (0,),
                 8, "Native campaign did not acknowledge READY")
        require(query(db, active) == (3, world, 60200, 1), "Campaign no longer active")
        result["host_start_to_campaign_ack_ms"] = elapsed(start)
        check_frame(receive(10, heartbeat), "ROUTED", identity)
        result["host_start_to_route_ms"] = elapsed(start)
        emit("STOP " + identity)
        try:
            check_frame(receive(32, heartbeat), "CLOSED", identity)
        except EOFError:
            if os.getenv("X1_INN_ROLE") != "drop":
                raise
            result["link_lost"] = True
            return
    finally:
        # A replacement worker queues CRASH. Only the native campaign may settle it.
        replacement = stack.enter_context(closing(LuaIPC(db)))
        ipc_call(replacement, "battle_init(1)")
        ipc_call(replacement, "battle_idle(497)")
        wait_for(lambda: proxy.evaluate("return ipc.battle_poll()")[0] == 4, 3, "Old worker still valid")
        time.sleep(1)
        request = Path(tempfile.gettempdir()) / f"coopx_save_{campaign.pid}"
        request.touch(exist_ok=False)
        try:
            log = runtime / "Logs/campaign.txt.log"
            wait_for(lambda: "verified slot=9" in log.read_text("utf-8", errors="replace"),
                     20, "Isolated save not verified")
            wait_for(lambda: free(db), 20, "Host did not release the slot")
        finally:
            request.unlink(missing_ok=True)
        require(fixture_save_version(name) == 6601, "Wrong save version")
        require(query(db, "SELECT count(*) FROM events WHERE cmd IN (3,4,5)") == (0,), "Unsettled event")
        result.update(save_verified=True, released=True)
    emit("ACK " + identity)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("role", choices=["prepare", "host", "guest"])
    parser.add_argument("module", type=Path)
    args = parser.parse_args()
    output = verify_module(args.module)
    release = output
    launcher = "CoopCampaignXLauncher.exe"
    if args.role == "prepare" and not FIXTURE.exists():
        FIXTURE.mkdir(exist_ok=False)
        build(FIXTURE, python27(), prepare=prepare)
    if args.role in ("host", "prepare"):
        output = (FIXTURE / "module").resolve(strict=True)
        require(BUILD.resolve() in output.parents and re.search(rb"(?m)^coop_runtime_fixture[ \t]",
                (output / "scripts.txt").read_bytes()), "Missing private fixture")
        for file in ("module.ini", "scenes.txt", "lua/coop/battle_ipc.lua"):
            require((output / file).read_bytes() == (release / file).read_bytes(),
                    "Private fixture mismatch " + file)
    require((release / "lua/coop/battle_ipc.lua").read_bytes() == SOURCE.read_bytes(), "Stale Lua")
    if args.role == "prepare":
        print("Private campaign fixture ready", output)
        return
    stage = BUILD / ("inn-" + args.role + "-" + secrets.token_hex(6))
    stage.mkdir()
    runtime = stage / "runtime"
    result = dict(role=args.role, playable_ms=None)
    try:
        name, module, storage = stage_runtime(output, runtime)
        if args.role == "host":
            shutil.copyfile(release / launcher, module / launcher)
        with ExitStack() as stack:
            (host if args.role == "host" else guest)(stack, runtime, name, module, storage, result)
    except Exception as error:
        result["error"] = str(error)
        raise
    finally:
        evidence = stage / "inn.json"
        evidence.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
        print(evidence, result, file=sys.stderr, flush=True)


if __name__ == "__main__":
    main()

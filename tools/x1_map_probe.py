"""Private WSE2 workload. Scripted parties only, no player identities or network clients."""
import argparse
from contextlib import ExitStack
from datetime import datetime
import json
import re
import statistics
import time

from run_coop_runtime import launch, sample_process, stage_runtime, unused_port
from test_coop_native_recovery import fixture_save_path, fixture_save_version
from validate_release import ROOT, build, go_validation, python27

# Track actual position changes and save stalls even with no connected clients.
# The launcher console drives the real-time tick when campaign time is stopped.
FIXTURE = """
coop_scripts += [
 ("coop_x1_probe", [
   (try_begin),
    (eq, "$g_coop_ipc_initialized", 1),
    (store_application_time, ":now"),
    (try_begin),
      (eq, "$x1_start", 0),
      (assign, "$x1_start", ":now"),
      (assign, "$x1_step", -1),
    (try_end),
    (store_sub, ":age", ":now", "$x1_start"),
    (store_div, ":step", ":age", 16000),
    (lt, ":step", 4),
    (try_begin),
      (neq, ":step", "$x1_step"),
      (assign, "$x1_step", ":step"),
      (assign, ":want", 0),
      (try_begin), (eq, ":step", 1), (assign, ":want", 16),
      (else_try), (eq, ":step", 2), (assign, ":want", 32),
      (else_try), (eq, ":step", 3), (assign, ":want", 64),
      (try_end),
      (set_spawn_radius, 1),
      (try_for_range, ":i", "$x1_n", ":want"),
        (store_mod, ":town", ":i", 20), (val_add, ":town", "p_town_1"),
        (spawn_around_party, ":town", "pt_looters"), (assign, ":p", reg0),
        (gt, ":p", 0),
        (party_clear, ":p"), (party_set_faction, ":p", "fac_neutral"),
        (party_add_members, ":p", "trp_farmer", 20),
        (party_set_ai_behavior, ":p", ai_bhvr_hold),
        (store_add, ":key", ":i", 3000), (party_set_slot, "p_main_party", ":key", ":p"),
      (try_end),
      (assign, "$x1_n", ":want"), (assign, "$x1_moves", 0),
      (assign, "$x1_saved", 0), (assign, "$x1_begin", 0), (assign, "$x1_end", 0),
    (try_end),
    (store_mod, ":within", ":age", 16000),
    (try_begin),
      (ge, ":now", "$x1_next"), (store_add, "$x1_next", ":now", 200),
      (set_fixed_point_multiplier, 100),
      (assign, "$x1_live", 0),
      (assign, ":dx", 15),
      (try_begin), (eq, "$x1_way", 1), (assign, ":dx", -15), (try_end),
      (store_sub, "$x1_way", 1, "$x1_way"),
      (try_for_range, ":i", 0, "$x1_n"),
        (store_add, ":key", ":i", 3000), (party_get_slot, ":p", "p_main_party", ":key"),
        (gt, ":p", 0), (party_is_active, ":p"), (val_add, "$x1_live", 1),
        (party_get_position, pos61, ":p"), (position_get_x, ":old", pos61),
        (store_add, ":new", ":old", ":dx"), (position_set_x, pos61, ":new"),
        (party_set_position, ":p", pos61), (party_get_position, pos61, ":p"),
        (position_get_x, ":actual", pos61), (neq, ":actual", ":old"), (val_add, "$x1_moves", 1),
      (try_end),
    (try_end),
    (try_begin),
      (ge, ":within", 2000), (eq, "$x1_begin", 0),
      (assign, "$x1_begin", ":now"), (assign, "$x1_moves", 0),
      (assign, "$x1_peak", 0), (assign, "$x1_gap", 0), (assign, "$x1_ticks", 0),
      (assign, "$x1_last", ":now"), (get_campaign_time, "$x1_ct"),
      (assign, reg1, "$x1_n"), (str_store_string, s60, "@[X1-PROBE] BEGIN {reg1}"),
      (call_script, "script_coop_server_log"),
    (try_end),
    (try_begin),
      (ge, ":within", 9000), (eq, "$x1_saved", 0), (assign, "$x1_saved", 1),
      (assign, "$g_coop_save_now", 1), (call_script, "script_coop_server_autosave"),
    (try_end),
    (try_begin),
      (gt, "$x1_begin", 0), (eq, "$x1_end", 0),
      (store_sub, ":gap", ":now", "$x1_last"), (assign, "$x1_last", ":now"),
      (val_max, "$x1_gap", ":gap"), (val_add, "$x1_ticks", 1),
      (ge, ":within", 15000), (assign, "$x1_end", 1),
      (assign, reg1, "$x1_n"), (assign, reg2, "$x1_live"), (assign, reg3, "$x1_moves"),
      (assign, reg4, "$x1_ticks"), (assign, reg5, "$x1_peak"), (assign, reg6, "$x1_gap"),
      (get_campaign_time, reg7), (val_sub, reg7, "$x1_ct"),
      (str_store_string, s60, "@[X1-PROBE] END {reg1} {reg2} {reg3} {reg4} {reg5} {reg6} {reg7}"),
      (call_script, "script_coop_server_log"),
    (try_end),
   (try_end),
 ]),
]
"""


def prepare(scratch):
    source = scratch / "module_coop_scripts.py"
    data = source.read_bytes()
    for marker, extra in [
        (b'] + _coop_trace_enter("tick", 1) + [', b'(call_script, "script_coop_x1_probe"),'),
        (b'(val_max, "$g_coop_tr_max_ms", ":dur"),', b'(val_max, "$x1_peak", ":dur"),'),
    ]:
        if data.count(marker) != 1:
            raise RuntimeError("Unexpected v66 trace layout")
        data = data.replace(marker, marker + b"\n      " + extra)
    source.write_bytes(data + FIXTURE.encode("ascii"))


def compile_fixture():
    stage = ROOT / "build" / ("map-load-" + datetime.now().strftime("%Y%m%d-%H%M%S-%f"))
    stage.mkdir(parents=True)
    print(stage, flush=True)
    output, _ = build(stage, python27(), prepare=prepare)
    return output


def run_round(output, runtime):
    name, module, storage = stage_runtime(output, runtime)
    save = fixture_save_path(name)
    if save.parent.exists():
        raise RuntimeError("Expected a new, isolated test profile")
    path = runtime / "Logs/campaign.txt.log"
    rows = []
    with ExitStack() as stack:
        p = launch(stack, runtime, name, module / "server",
                   "mb_warband_wse2_dedicated_campaign_x64.exe", unused_port(42300))
        for n in [0, 16, 32, 64]:
            deadline = time.perf_counter() + 28
            start = None
            memory = []
            while time.perf_counter() < deadline and p.poll() is None:
                time.sleep(.05)
                log = path.read_text(encoding="utf-8", errors="replace").replace("_", " ")
                marker = f"[X1-PROBE] BEGIN {n}"
                if marker not in log:
                    continue
                tail = log.split(marker, 1)[1]
                cpu, ram, _ = sample_process(p)
                now = time.perf_counter()
                if not start:
                    start = now, cpu
                memory.append(ram)
                done = re.search(r"\[X1-PROBE\] END (\d+) (\d+) (\d+) (\d+) (\d+) (\d+) (-?\d+)", tail)
                if done:
                    goal, active, moves, ticks, peak, gap, advance = map(int, done.groups())
                    saved = re.findall(r"KAYIT: dunya kaydedildi .*?sure=(\d+)ms, boyut=(-?\d+)", tail)
                    elapsed = now - start[0]
                    if goal != n or active != n or moves < n * 30 or not saved or elapsed < 11:
                        raise RuntimeError(f"Invalid workload {done.groups()}, saves={saved}, seconds={elapsed}")
                    if re.search("SCRIPT ERROR|ERROR ON OPCODE|KAYIT dogrulanamadi", log, re.I):
                        raise RuntimeError("Inspect runtime error in " + str(path))
                    if len(saved) != 1 or fixture_save_version(name) != 6601:
                        raise RuntimeError("Expected one verified X1 save in the private profile")
                    rows.append(dict(parties=n, moves=moves, seconds=round(elapsed, 3),
                                     cpu_one_core_pct=round((cpu-start[1])/elapsed/10, 2),
                                     working_set_mib=round(statistics.median(memory)/(1024**2), 2),
                                     peak_sample_mib=round(max(memory)/(1024**2), 2),
                                     ticks=ticks, max_script_ms=peak, max_interval_ms=gap,
                                     clock_delta=advance, verified_save_ms=int(saved[-1][0]),
                                     save_bytes=save.stat().st_size, save_version=fixture_save_version(name)))
                    print(rows[-1], flush=True)
                    break
            else:
                raise RuntimeError(f"Incomplete {n}-party window, see {path}")
    return rows


def measure(output, rounds):
    output = output.resolve(strict=True)
    if (output.parent.parent != (ROOT / "build").resolve() or not output.parent.name.startswith("map-load-")
            or output.name != "module" or (output / "build-manifest.json").exists()
            or b"coop_x1_probe" not in (output / "scripts.txt").read_bytes()):
        raise RuntimeError("Only an isolated map-load fixture is permitted")
    report = {"scope": "X1 WSE2 synthetic party position writes, no clients", "rounds": []}
    base = output.parent / datetime.now().strftime("sample-%H%M%S-%f")
    base.mkdir()
    for i in range(rounds):
        report["rounds"].append(run_round(output, base / str(i)))
        (base / "metrics.json").write_text(json.dumps(report, indent=2)+"\n", encoding="utf-8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rounds", type=int, choices=range(1, 6), default=3)
    args = parser.parse_args()
    folder = compile_fixture()
    go_validation(folder)
    measure(folder, args.rounds)

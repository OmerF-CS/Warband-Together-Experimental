"""WSE2 recovery fixture. Compiles a private test module, never a release asset."""
import argparse
from contextlib import ExitStack, closing
import ctypes
from datetime import datetime
import json
from pathlib import Path
import re
import sqlite3
import struct
import tempfile
import time
from uuid import UUID

from run_coop_runtime import launch, stage_runtime, stop, unused_port, wait_for
from validate_release import ROOT, build, go_validation, python27


FIXTURE = """
coop_scripts += [
  ("coop_runtime_fixture", [
    (try_begin),
      (multiplayer_is_server),
      (multiplayer_is_campaign),
      (eq, "$g_coop_ipc_initialized", 1),
      (eq, "$g_coop_runtime_fixture_started", 0),
      (lua_set_top, 0),
      (lua_push_int, "scn_town_6_tavern"), (lua_push_int, coop_battle_field_scene),
      (lua_call, "@coop_ipc_campaign_find_free", 2),
      (lua_to_int, ":slot", 1),
      (lua_set_top, 0),
      (is_between, ":slot", 0, coop_battle_max_slots),
      (assign, "$g_coop_runtime_fixture_started", 1),
      (party_get_slot, reg1, "p_main_party", slot_party_coop_world_test_mode),
      (lua_set_top, 0), (lua_push_int, 123), (lua_call, "@coop_test_allowed", 1),
      (lua_to_int, reg2, 1), (lua_set_top, 0),
      (str_store_string, s60, "@[COOP-RUNTIME] test_mode={reg1} grant={reg2}"),
      (call_script, "script_coop_server_log"),
      (store_add, ":meta", "p_coop_player_00", ":slot"),
      (party_set_slot, ":meta", slot_battle_meta_active, 1),
      (party_set_slot, ":meta", slot_battle_meta_id, 60200),
      (party_set_slot, ":meta", slot_battle_meta_mode, 1),
      (party_set_slot, ":meta", slot_battle_meta_num_p, 1),
      (party_set_slot, ":meta", slot_battle_meta_parties_begin, "p_coop_player_00"),
      (dict_create, ":d"),
      (dict_set_int, ":d", "@battle_id", 60200),
      (dict_set_int, ":d", "@mode", 1),
      (dict_set_int, ":d", "@num_parties", 1),
      (dict_set_int, ":d", "@scene_id", "scn_town_6_tavern"),
      (dict_set_int, ":d", "@skind", coop_scene_tavern),
      (store_application_time, ":now"),
      (call_script, "script_coop_server_publish_session", ":slot", 60200, ":d", ":now"),
      (assign, reg1, reg0),
      (dict_free, ":d"),
      (str_store_string, s60, "@[COOP-RUNTIME] checkpoint_start={reg1}"),
      (call_script, "script_coop_server_log"),
    (try_end),
  ]),
]
"""


def prepare(scratch):
    triggers = scratch / "module_simple_triggers.py"
    data = triggers.read_bytes()
    old = b'(call_script, "script_coop_server_realtime_tick"),'
    assert data.count(old) == 1
    triggers.write_bytes(data.replace(old, old + b'\n    (call_script, "script_coop_runtime_fixture"),'))
    coops = scratch / "module_coop_scripts.py"
    coops.write_bytes(coops.read_bytes() + FIXTURE.encode("ascii"))


def state(path):
    if not path.is_file():
        return None
    with closing(sqlite3.connect(path)) as db:
        try:
            return db.execute("SELECT state,generation,battle_id FROM slots WHERE slot=1").fetchone()
        except sqlite3.OperationalError:
            return None


def fixture_save_path(module_name):
    # Use the same Windows Documents known folder as WSE2.
    folder_id = (ctypes.c_ubyte * 16).from_buffer_copy(
        UUID("FDD39AD0-238F-46AF-ADB4-6C85480369C7").bytes_le)
    location = ctypes.c_void_p()
    if ctypes.windll.shell32.SHGetKnownFolderPath(folder_id, 0, None, ctypes.byref(location)) != 0:
        raise RuntimeError("Windows Documents could not be resolved for the isolated fixture.")
    try:
        documents = Path(ctypes.wstring_at(location.value))
    finally:
        ctypes.windll.ole32.CoTaskMemFree(location)
    return documents / "Mount&Blade Warband WSE2" / module_name / "Savegames/sg09.sav"


def fixture_save_version(module_name):
    with fixture_save_path(module_name).open("rb") as stream:
        magic, game_version, module_version = struct.unpack("<4sII", stream.read(12))
    if magic != b"WRDR" or game_version != 1174:
        raise RuntimeError("Unexpected save header in the isolated fixture.")
    return module_version


def main(fixture_module=None, test_world=False):
    stage = ROOT / "build" / ("native-checkpoint-" + datetime.now().strftime("%Y%m%d-%H%M%S-%f"))
    stage.mkdir(parents=True)
    if fixture_module is None:
        output, _ = build(stage, python27(), prepare=prepare)
        go_validation(output)
    else:
        output = fixture_module.resolve(strict=True)
        if ((ROOT / "build").resolve() not in output.parents
                or not output.parent.name.startswith("native-checkpoint-")
                or output.name != "module"
                or not re.search(rb"(?m)^coop_runtime_fixture[ \t]", (output / "scripts.txt").read_bytes())):
            raise RuntimeError("Only an isolated native recovery fixture can be reused.")
        if (output / "module.ini").read_bytes() != (ROOT / "module_files/module.ini").read_bytes():
            raise RuntimeError("The recovery fixture's module.ini differs from the current source.")
    if not (output / "CoopCampaignXLauncher.exe").is_file():
        raise RuntimeError("Build a new recovery fixture with the console tick helper.")
    runtime = stage / "runtime"
    module_name, module, storage = stage_runtime(output, runtime)
    db = storage / "coop_battle_ipc.db"
    port = unused_port(42000)
    evidence = {}

    def launch_campaign(stack, restored=False):
        return launch(stack, runtime, module_name, module / "server", "mb_warband_wse2_dedicated_campaign_x64.exe",
                      port, load_save=restored, test_world=test_world)

    def state_until(wanted):
        row = state(db)
        return row if row and row[0] == wanted else None

    try:
        with ExitStack() as stack:
            campaign = launch_campaign(stack)
            launch(stack, runtime, module_name, module / "server", "mb_warband_wse2_dedicated_x64.exe",
                   unused_port(port + 1), index=1)
            ready = wait_for(lambda: state_until(3), 65, "No READY after the native save checkpoint.")
            evidence["checkpoint_and_READY"] = ready
            initial_log = (runtime / "Logs/campaign.txt.log").read_text(encoding="utf-8", errors="replace")
            expected_mode = int(test_world)
            if f"test mode={expected_mode} grant={expected_mode}" not in initial_log and f"test_mode={expected_mode} grant={expected_mode}" not in initial_log:
                raise RuntimeError("The world test-mode flag or console grant did not match the selected fixture mode.")
            evidence["test_mode_grant"] = expected_mode
            # The campaign clock is stopped (no clients). Its console must still
            # consume later IPC events before the next world load or player join.
            time.sleep(5)
            samples = []
            for number in range(3):
                with closing(sqlite3.connect(db)) as cx:
                    event = cx.execute("INSERT INTO events(target,slot,cmd,a) VALUES('campaign',1,11,?)", (number,)).lastrowid
                    cx.commit()
                began = time.perf_counter()
                def consumed():
                    with closing(sqlite3.connect(db)) as cx:
                        return cx.execute("SELECT COUNT(*) FROM events WHERE id=?", (event,)).fetchone()[0] == 0
                wait_for(consumed, 3, "Paused campaign did not consume IPC.")
                samples.append(round((time.perf_counter() - began) * 1000, 1))
                time.sleep(1)
            evidence["paused_ipc_ms"] = samples
            # The fixture requires a durable active-battle checkpoint before the forced exit.
            # Production deliberately batches autosaves; request the real console save path.
            request = Path(tempfile.gettempdir()) / f"coopx_save_{campaign.pid}"
            try:
                request.write_bytes(b"")
                log = runtime / "Logs/campaign.txt.log"
                wait_for(lambda: "KAYIT ODA: verified slot=9" in log.read_text(encoding="utf-8", errors="replace")
                         or "KAYIT_ODA: verified slot=9" in log.read_text(encoding="utf-8", errors="replace"),
                         20, "Explicit campaign save did not verify slot 9.")
            finally:
                request.unlink(missing_ok=True)
            stop(campaign)
            expected_version = int(re.search(r"(?m)^module_version\s*=\s*(\d+)",
                                             (module / "module.ini").read_text(encoding="utf-8"))[1])
            evidence["module_save_version"] = fixture_save_version(module_name)
            if evidence["module_save_version"] != expected_version:
                raise RuntimeError("WSE2 did not write the current module save version.")
            end = wait_for(lambda: (row if (row := state(db)) and row[0] == 4 else None),
                           90, "Scene did not durably publish END with the campaign stopped.")
            evidence["durable_END_while_campaign_offline"] = end
            launch_campaign(stack, restored=True)
            ack = wait_for(lambda: state_until(0), 65, "The restored campaign did not acknowledge END.")
            if ack[1] != ready[1]:
                raise RuntimeError("Recovered a different generation.")
            with closing(sqlite3.connect(db)) as cx:
                rows = cx.execute("SELECT target FROM events WHERE cmd=3 AND generation=?", (ready[1],)).fetchall()
            if rows:
                raise RuntimeError(f"Result remained queued or was quarantined: {rows}")
            evidence["same_generation_settled_after_restart"] = ack
            restored_log = (runtime / "Logs/campaign.txt.restored.log").read_text(
                encoding="utf-8", errors="replace")
            evidence["restored_successful_saves"] = restored_log.count("Savegame succeded!")
            evidence["restored_unconfirmed_checkpoints"] = restored_log.count("Session checkpoint not confirmed")
    except Exception as error:
        evidence["error"] = str(error)
        raise
    finally:
        report = stage / "native-checkpoint.json"
        report.write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
        print(f"Native checkpoint/restart evidence: {report}", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--fixture-module", type=Path, help="reuse an already compiled isolated fixture")
    parser.add_argument("--test-world", action="store_true", help="explicit isolated test-world flag and UID grant")
    args = parser.parse_args()
    main(args.fixture_module, args.test_world)

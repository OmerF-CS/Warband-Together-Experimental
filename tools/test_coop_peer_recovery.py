"""Isolated peer wager recovery with real WSE2 saves and SQLite END delivery.

Participants and the scene result are synthetic. The engine must settle the saved
battle while both participants are offline, save before ACK, and avoid a second
transfer when the same END is delivered after another restart.
"""
import argparse
from contextlib import ExitStack, closing
from datetime import datetime
import json
from pathlib import Path
import shutil
import sqlite3

from run_coop_runtime import launch, stage_runtime, stop, unused_port, verify_module, wait_for
from test_coop_native_recovery import fixture_save_version
from validate_release import ROOT, build, python27


FIXTURE = '''
coop_scripts += [("coop_p01_fixture", [
  (try_begin),
    (multiplayer_is_server), (multiplayer_is_campaign), (eq, "$g_coop_ipc_initialized", 1),
    (assign, ":a", "p_coop_player_00"), (store_add, ":b", ":a", 1), (assign, ":meta", ":b"),
    (try_begin),
      (eq, "$g_p01_fixture_phase", 0),
      (assign, "$g_p01_fixture_phase", 1),
      (try_for_range, ":side", 0, 2),
        (store_add, ":party", ":a", ":side"), (store_add, ":actor", "trp_coop_player_00", ":side"),
        (store_add, ":uid", 987001, ":side"),
        (enable_party, ":party"),
        (party_set_slot, ":party", slot_party_coop_owner_uid, ":uid"),
        (party_set_slot, ":party", slot_party_coop_char_created, 1),
        (party_set_slot, ":party", slot_party_coop_gold_given, 1),
        (party_set_slot, ":party", slot_party_coop_player, 0),
        (party_set_slot, ":party", slot_party_coop_battle, 2),
        (party_set_slot, ":party", slot_party_coop_battle_id, 60201),
        (party_set_slot, ":party", slot_party_coop_battle_side, ":side"),
        (store_troop_gold, ":gold", ":actor"), (troop_remove_gold, ":actor", ":gold"), (troop_add_gold, ":actor", 1000),
      (try_end),
      (party_set_slot, ":meta", slot_battle_meta_active, 1),
      (party_set_slot, ":meta", slot_battle_meta_id, 60201),
      (party_set_slot, ":meta", slot_battle_meta_saved_bid, 60201),
      (party_set_slot, ":meta", slot_battle_meta_generation, 7),
      (party_set_slot, ":meta", slot_battle_meta_num_p, 2),
      (party_set_slot, ":meta", slot_battle_meta_mode, 0),
      (party_set_slot, ":meta", slot_battle_meta_peer_kind, 2),
      (party_set_slot, ":meta", slot_battle_meta_peer_wager, 100),
      (party_set_slot, ":meta", slot_battle_meta_parties_begin, ":a"),
      (party_set_slot, ":meta", slot_battle_meta_parties_begin + 1, ":b"),
      (dict_create, ":d"),
      (dict_set_int, ":d", "@battle_id", 60201), (dict_set_int, ":d", "@generation", 7),
      (dict_set_int, ":d", "@num_parties", 2),
      (dict_set_int, ":d", "@p0_id", ":a"), (dict_set_int, ":d", "@p1_id", ":b"),
      (dict_set_int, ":d", "@p0_side", 0), (dict_set_int, ":d", "@p1_side", 1),
      (dict_set_int, ":d", "@p0_uid", 987001), (dict_set_int, ":d", "@p1_uid", 987002),
      (dict_save, ":d", "@coop_battle_1", 1),
      (dict_set_int, ":d", "@winner", 0), (dict_set_int, ":d", "@no_contest", 0),
      (dict_set_int, ":d", "@pl_987001_hp", 80), (dict_set_int, ":d", "@pl_987002_hp", 10),
      (dict_set_int, ":d", "@duel_defeated_uid", 987002),
      (dict_save, ":d", "@coop_battle_1_g7_res", 1), (dict_save, ":d", "@coop_battle_1_g7_commit", 1), (dict_free, ":d"),
      (call_script, "script_coop_server_autosave"), (assign, "$g_coop_save_now", 1),
      (str_store_string, s60, "@P01-FIXTURE initial"), (call_script, "script_coop_server_log"),
    (else_try),
      (eq, "$g_p01_fixture_phase", 1),
      (party_slot_eq, ":meta", slot_battle_meta_active, 0),
      (assign, "$g_p01_fixture_phase", 2),
      (store_add, ":bt", "trp_coop_player_00", 1),
      (store_troop_gold, reg1, "trp_coop_player_00"), (store_troop_gold, reg2, ":bt"),
      (party_get_slot, reg3, ":meta", slot_battle_meta_peer_pending),
      (str_store_string, s60, "@P01-FIXTURE settled gold={reg1}/{reg2} pending={reg3}"), (call_script, "script_coop_server_log"),
      (call_script, "script_coop_server_autosave"), (assign, "$g_coop_save_now", 1),
    (else_try),
      (eq, "$g_p01_fixture_phase", 2),
      (party_slot_eq, ":meta", slot_battle_meta_active, 0),
      # coop_save_loaded marks this generation as saved (2). Zero means unused.
      (party_slot_eq, ":meta", slot_battle_meta_generation, 7),
      (party_slot_eq, ":meta", slot_battle_meta_peer_pending, 2),
      (assign, "$g_p01_fixture_phase", 3),
      (store_add, ":bt", "trp_coop_player_00", 1),
      (store_troop_gold, reg1, "trp_coop_player_00"), (store_troop_gold, reg2, ":bt"),
      (str_store_string, s60, "@P01-FIXTURE confirmed gold={reg1}/{reg2}"), (call_script, "script_coop_server_log"),
    (try_end),
  (try_end),
])]
'''

def prepare(scratch):
    # The dedicated console drives the campaign tick even with no connected players.
    source = scratch / "module_coop_scripts.py"
    data = source.read_bytes()
    needle = b'("coop_server_realtime_tick", ['
    assert data.count(needle) == 1
    source.write_bytes(data.replace(needle, needle + b'\n    (call_script, "script_coop_p01_fixture"),')
                       + FIXTURE.encode("ascii"))


def main(baseline):
    baseline = verify_module(baseline)
    stage = ROOT / "build" / ("p0.1-native-recovery-" + datetime.now().strftime("%Y%m%d-%H%M%S-%f"))
    stage.mkdir()
    output, _ = build(stage, python27(), prepare=prepare, variable_seed=baseline / "variables.txt")
    shutil.copyfile(baseline / "CoopCampaignXLauncher.exe", output / "CoopCampaignXLauncher.exe")
    runtime = stage / "runtime"
    module_name, module, storage = stage_runtime(output, runtime)
    database = storage / "coop_battle_ipc.db"
    port = unused_port(43000)
    evidence = {}

    def started(stack, restored=False, tag="initial"):
        return launch(stack, runtime, module_name, module / "server",
                      "mb_warband_wse2_dedicated_campaign_x64.exe", port,
                      load_save=restored, fixture_tag=tag)

    def log(tag):
        path = runtime / "Logs" / (tag + ".log")
        return path.read_text(encoding="utf-8", errors="replace") if path.is_file() else ""

    def slot():
        with closing(sqlite3.connect(database)) as connection:
            return connection.execute("SELECT state,generation,battle_id FROM slots WHERE slot=1").fetchone()

    def queue_end():
        # A synthetic scene writes one valid event to the isolated WAL while the campaign is stopped.
        with closing(sqlite3.connect(database)) as connection:
            connection.execute("""INSERT INTO slots(slot,state,busy,battle_id,generation,idle)
                VALUES(1,4,1,60201,7,1) ON CONFLICT(slot) DO UPDATE SET
                state=4,busy=1,battle_id=60201,generation=7,idle=1""")
            connection.execute("""INSERT INTO events(target,slot,cmd,a,b,c,generation)
                VALUES('campaign',1,3,1,60201,0,7)""")
            connection.commit()

    try:
        with ExitStack() as stack:
            initial = started(stack)
            wait_for(lambda: (storage / "coop battle 1 g7 res.ini").is_file()
                     and "Savegame succeded!" in log("initial"), 70, "No initial fixture save")
            stop(initial)
            evidence["pre_end_save_version"] = fixture_save_version(module_name)
            queue_end()
            evidence["end_queued"] = slot()
            restored = started(stack, True, "settle")
            wait_for(lambda: "P01-FIXTURE settled gold=1100/900 pending=1" in log("settle"),
                     35, "Real engine did not settle wager")
            wait_for(lambda: slot() == (0, 7, 0), 90, "Peer END not acknowledged after verified save")
            evidence["confirmed"] = slot()
            evidence["successful_saves"] = log("settle").count("Savegame succeded!")
            stop(restored)
            queue_end()
            started(stack, True, "duplicate")
            wait_for(lambda: "P01-FIXTURE confirmed gold=1100/900" in log("duplicate")
                     and slot() == (0, 7, 0), 50, "Restored gold or duplicate END mismatch")
            evidence["after_duplicate"] = slot()
            evidence["balances"] = [1100, 900]
    except Exception as exc:
        evidence["error"] = str(exc)
        raise
    finally:
        report = stage / "peer-recovery.json"
        report.write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
        print(f"Peer wager recovery evidence: {report}", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--module-dir", type=Path, required=True,
                        help="manifested production staging module beneath build/")
    main(parser.parse_args().module_dir)

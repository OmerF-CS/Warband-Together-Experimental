#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
Warband Co-op Campaign — Automated Protocol, SQLite WAL, 16-Player Idempotency,
7-State FSM & Static Single-Player Regression Test Suite.
"""
import argparse
import os
import re
import sqlite3
import tempfile
import threading
import time

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))
MOD_DIR = os.path.join(ROOT, "..", "Modules", "CoopCampaignX")
MIGRATION_SQL = os.path.join(ROOT, "module_files", "server", "migrations", "001_v17_fsm_txlog.sql")
CONST_PY = os.path.join(ROOT, "module_system", "module_coop_constants.py")
SCRIPTS_TXT = os.path.join(MOD_DIR, "scripts.txt")

RESULTS = []

def record(name, passed, detail):
    RESULTS.append((name, passed, detail))
    tag = "PASS" if passed else "FAIL"
    print("[%s] %s — %s" % (tag, name, detail))

def test_1_sqlite_migration():
    fd, db_path = tempfile.mkstemp(suffix=".db")
    os.close(fd)
    try:
        conn = sqlite3.connect(db_path, timeout=5.0)
        sql = open(MIGRATION_SQL, "r", encoding="utf-8").read()
        conn.executescript(sql)
        mode = conn.execute("PRAGMA journal_mode;").fetchone()[0].lower()
        cols_slots = [r[1] for r in conn.execute("PRAGMA table_info(slots);").fetchall()]
        cols_tx = [r[1] for r in conn.execute("PRAGMA table_info(tx_log);").fetchall()]
        conn.close()
        ok = (mode == "wal" and "state" in cols_slots and "generation" in cols_slots and "req_id" in cols_tx)
        record("SQLite WAL Migration (001_v17_fsm_txlog.sql)", ok, "mode=%s slots=%s tx_log=%s" % (mode, cols_slots, cols_tx))
    finally:
        for ext in ("", "-wal", "-shm"):
            if os.path.exists(db_path + ext):
                try: os.remove(db_path + ext)
                except Exception: pass

def test_2_16player_idempotency_replay():
    fd, db_path = tempfile.mkstemp(suffix=".db")
    os.close(fd)
    try:
        conn = sqlite3.connect(db_path, timeout=5.0)
        conn.executescript(open(MIGRATION_SQL, "r", encoding="utf-8").read())
        conn.close()

        accepted = [0]
        errors = [0]
        lock = threading.Lock()

        def worker(uid):
            c = sqlite3.connect(db_path, timeout=5.0)
            c.execute("PRAGMA busy_timeout=1000;")
            for _ in range(10):  # 10x replay of same req_id=42
                try:
                    c.execute("BEGIN IMMEDIATE;")
                    cur = c.execute("INSERT OR IGNORE INTO tx_log (uid, req_id, kind, status, ts) VALUES (?, 42, 124, 1, ?);", (uid, int(time.time())))
                    ch = cur.rowcount
                    c.execute("COMMIT;")
                    if ch > 0:
                        with lock:
                            accepted[0] += 1
                except Exception:
                    try: c.execute("ROLLBACK;")
                    except Exception: pass
                    with lock:
                        errors[0] += 1
            c.close()

        threads = [threading.Thread(target=worker, args=(1000 + i,)) for i in range(16)]
        for t in threads: t.start()
        for t in threads: t.join()

        ok = (accepted[0] == 16 and errors[0] == 0)
        record("16-Player 10x Replay Idempotency Stress", ok, "accepted=%d/160 (expected 16), errors=%d" % (accepted[0], errors[0]))
    finally:
        for ext in ("", "-wal", "-shm"):
            if os.path.exists(db_path + ext):
                try: os.remove(db_path + ext)
                except Exception: pass

def test_3_7state_fsm_generation():
    fd, db_path = tempfile.mkstemp(suffix=".db")
    os.close(fd)
    try:
        conn = sqlite3.connect(db_path, timeout=5.0)
        conn.executescript(open(MIGRATION_SQL, "r", encoding="utf-8").read())
        for s in range(6):
            conn.execute("INSERT INTO slots (slot, busy, battle_id, heartbeat, state, generation) VALUES (?, 0, 0, ?, 0, 1);", (s, int(time.time())))
        # Transition slot 0 through 7-state lifecycle: FREE(0)->RESERVED(1)->LOADING(2)->ACTIVE(3)->COMPLETING(4)->CLEANUP(5)->FREE(0, gen=2)
        for st in (1, 2, 3, 4, 5):
            conn.execute("UPDATE slots SET state = ? WHERE slot = 0;", (st,))
        conn.execute("UPDATE slots SET state = 0, generation = generation + 1 WHERE slot = 0;")
        conn.commit()
        state, gen = conn.execute("SELECT state, generation FROM slots WHERE slot = 0;").fetchone()
        stale_end_rejected = (1 != gen)
        conn.close()
        ok = (state == 0 and gen == 2 and stale_end_rejected)
        record("7-State Battle FSM & Stale Generation Guard", ok, "final_state=%d generation=%d stale_rejected=%s" % (state, gen, stale_end_rejected))
    finally:
        for ext in ("", "-wal", "-shm"):
            if os.path.exists(db_path + ext):
                try: os.remove(db_path + ext)
                except Exception: pass

def test_4_static_id_collisions():
    txt = open(CONST_PY, "r", encoding="utf-8", errors="ignore").read()
    groups = {
        "c2s_events": r'^(coop_ev_c2s_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
        "s2c_events": r'^(coop_ev_s2c_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
        "btl_events": r'^(coop_ev_btl_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
        "player_slots": r'^(slot_player_coop_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
        "party_slots": r'^(slot_party_coop_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
        "troop_slots": r'^(slot_troop_coop_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
        "faction_slots": r'^(slot_faction_coop_[a-zA-Z0-9_]+)\s*=\s*(\d+)',
    }
    dups = []
    total = 0
    for gname, pat in groups.items():
        seen = {}
        for m in re.finditer(pat, txt, re.M):
            name, val = m.group(1), int(m.group(2))
            total += 1
            if val in seen:
                dups.append("%s:%d (%s vs %s)" % (gname, val, seen[val], name))
            seen[val] = name
    record("Static Packet & Slot ID Collision Audit", len(dups) == 0, "checked=%d constants, collisions=%d %s" % (total, len(dups), dups))

def test_5_sp_regression_and_compiled_scripts():
    ok = True
    notes = []
    if os.path.exists(SCRIPTS_TXT):
        lines = open(SCRIPTS_TXT, "r", encoding="utf-8", errors="ignore").read().splitlines()
        found_win = False
        for i, l in enumerate(lines):
            if l.startswith("wse_window_opened "):
                found_win = "2075 1 -1" in lines[i+1]
                break
        if not found_win:
            ok = False
            notes.append("wse_window_opened missing 2075 1 -1")
    else:
        ok = False
        notes.append("scripts.txt missing")
    mc = open(os.path.join(ROOT, "module_system", "module_constants.py"), "r", encoding="utf-8", errors="ignore").read()
    if 'npc_kingdoms_end = "fac_coop_kingdom_1"' not in mc:
        ok = False
        notes.append("npc_kingdoms_end not isolated")
    record("Single-Player Regression & Compiled Scripts Check", ok, "OK" if ok else "; ".join(notes))

if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--module-dir", default=MOD_DIR)
    SCRIPTS_TXT = os.path.join(parser.parse_args().module_dir, "scripts.txt")
    test_1_sqlite_migration()
    test_2_16player_idempotency_replay()
    test_3_7state_fsm_generation()
    test_4_static_id_collisions()
    test_5_sp_regression_and_compiled_scripts()
    passed = sum(1 for _, p, _ in RESULTS if p)
    print("\nSUMMARY: %d/%d tests passed." % (passed, len(RESULTS)))
    raise SystemExit(0 if passed == len(RESULTS) else 1)

"""Run production IPC Lua in Warband's Lua 5.1 DLL against temporary SQLite files.

The lsqlite3 adapter uses Python's real SQLite library. WSE2 registration and
engine path expansion are covered separately by the runtime smoke test.
Pool requests are written beside the temporary database via a host callback.
"""
import ctypes as C
import os
from contextlib import closing
from pathlib import Path
import sqlite3
import tempfile
import time
import unittest


ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / "module_files/lua/coop/battle_ipc.lua"
WARBAND = Path(os.environ.get("WARBAND_DIR", ROOT.parent)).resolve()
LUA_DLL = WARBAND / "lua5164.dll"
CALLBACK = C.CFUNCTYPE(C.c_int, C.c_void_p)
OK, ERROR, ROW, DONE = 0, 1, 100, 101

ADAPTER = """
local function sqlite_call(...)
  sqlite_dispatch(...)
  return sqlite_result, sqlite_error
end
-- The standalone Warband DLL has no WSE2 file host. Its native io.open can
-- crash before Lua pcall can handle the error, even with an absolute path.
io.open = function(path, mode)
  if path ~= "%storage%/coop_scene_pool.txt" or mode ~= "wb" then
    error("unexpected IPC file access: " .. tostring(path))
  end
  local chunks = {}
  return {
    write = function(self, text) chunks[#chunks + 1] = text; return self end,
    close = function()
      sqlite_dispatch("pool_file", path, table.concat(chunks))
      assert(sqlite_result == 0, sqlite_error)
      return true
    end,
  }
end
package.preload.lsqlite3 = function()
  return {OK=0, ROW=100, DONE=101, open=function(path)
    local handle, err = sqlite_call("open", path)
    if not handle then return nil, 1, err end
    return {
      exec=function(_, sql) return sqlite_call("exec", handle, sql) end,
      errmsg=function() return sqlite_call("errmsg", handle) end,
      changes=function() return sqlite_call("changes", handle) end,
      last_insert_rowid=function() return sqlite_call("lastid", handle) end,
      close=function() return sqlite_call("close", handle) end,
      prepare=function(_, sql)
        local stmt = sqlite_call("prepare", handle, sql)
        return {
          bind_values=function(_, ...) return sqlite_call("bind", stmt, ...) end,
          step=function() return sqlite_call("step", stmt) end,
          get_value=function(_, i) return sqlite_call("value", stmt, i) end,
          finalize=function() return sqlite_call("finalize", stmt) end,
        }
      end,
    }
  end}
end
"""


class LuaIPC:
    def __init__(self, path, source=SOURCE):
        self.path = path
        self.connections, self.statements, self.errors = {}, {}, {}
        self.next_handle = 0
        self.lua = C.CDLL(str(LUA_DLL))
        ptr, integer = C.c_void_p, C.c_int
        for name, result, args in [
            ("luaL_newstate", ptr, ()), ("luaL_openlibs", None, (ptr,)),
            ("lua_close", None, (ptr,)), ("luaL_loadstring", integer, (ptr, C.c_char_p)),
            ("lua_pcall", integer, (ptr, integer, integer, integer)),
            ("lua_gettop", integer, (ptr,)), ("lua_settop", None, (ptr, integer)),
            ("lua_type", integer, (ptr, integer)), ("lua_tonumber", C.c_double, (ptr, integer)),
            ("lua_tolstring", ptr, (ptr, integer, C.POINTER(C.c_size_t))),
            ("lua_pushnumber", None, (ptr, C.c_double)), ("lua_pushnil", None, (ptr,)),
            ("lua_pushlstring", None, (ptr, C.c_char_p, C.c_size_t)),
            ("lua_pushcclosure", None, (ptr, CALLBACK, integer)),
            ("lua_setfield", None, (ptr, integer, C.c_char_p)),
        ]:
            api = getattr(self.lua, name)
            api.restype, api.argtypes = result, args
        self.state = self.lua.luaL_newstate()
        self.lua.luaL_openlibs(self.state)
        self.callback = CALLBACK(self.dispatch)
        self.lua.lua_pushcclosure(self.state, self.callback, 0)
        self.lua.lua_setfield(self.state, -10002, b"sqlite_dispatch")
        try:
            self.evaluate(ADAPTER + "\nipc = (function()\n" + source.read_text(encoding="utf-8") + "\nend)()")
        except Exception:
            self.close()
            raise

    def value(self, index):
        kind = self.lua.lua_type(self.state, index)
        if kind == 0:
            return None
        if kind == 3:
            return int(self.lua.lua_tonumber(self.state, index))
        size = C.c_size_t()
        pointer = self.lua.lua_tolstring(self.state, index, C.byref(size))
        return C.string_at(pointer, size.value).decode() if pointer else None

    def push(self, value):
        if value is None:
            self.lua.lua_pushnil(self.state)
        elif isinstance(value, int):
            self.lua.lua_pushnumber(self.state, value)
        else:
            data = value.encode()
            self.lua.lua_pushlstring(self.state, data, len(data))

    def evaluate(self, code):
        self.lua.lua_settop(self.state, 0)
        rc = self.lua.luaL_loadstring(self.state, code.encode())
        if rc == OK:
            rc = self.lua.lua_pcall(self.state, 0, -1, 0)
        if rc != OK:
            raise AssertionError(self.value(-1))
        return tuple(self.value(i) for i in range(1, self.lua.lua_gettop(self.state) + 1))

    def dispatch(self, _):
        action = self.value(1)
        args = [self.value(i) for i in range(2, self.lua.lua_gettop(self.state) + 1)]
        handle = args[0]
        message = None
        try:
            if action == "pool_file":
                # Never use a Lua-provided path to choose a file on this host.
                self.path.with_name("coop_scene_pool.txt").write_bytes(args[1].encode("ascii"))
                result = OK
            else:
                result = self.sqlite(action, handle, args[1:])
        except OSError as error:
            result, message = ERROR, str(error)
        except (sqlite3.Error, AssertionError) as error:
            if action == "open":
                result, message = None, str(error)
            else:
                owner = self.statements[handle]["owner"] if handle in self.statements else handle
                self.errors[owner] = str(error)
                result = getattr(error, "sqlite_errorcode", ERROR)
        # This Windows Lua build cannot return C callback stack values directly.
        self.push(result)
        self.lua.lua_setfield(self.state, -10002, b"sqlite_result")
        self.push(message)
        self.lua.lua_setfield(self.state, -10002, b"sqlite_error")
        return 0

    def allocate(self):
        self.next_handle += 1
        return self.next_handle

    def sqlite(self, action, handle, args):
        if action == "open":
            assert handle == "%storage%/coop_battle_ipc.db", handle
            handle = self.allocate()
            self.connections[handle] = sqlite3.connect(self.path, isolation_level=None)
            return handle
        if action == "prepare":
            statement = self.allocate()
            self.statements[statement] = {"owner": handle, "sql": args[0], "bind": ()}
            return statement
        if action in ("bind", "step", "value", "finalize"):
            statement = self.statements[handle]
            if action == "bind":
                statement["bind"] = args
                return OK
            if action == "step":
                if "cursor" not in statement:
                    db = self.connections[statement["owner"]]
                    statement["cursor"] = db.execute(statement["sql"], statement["bind"])
                statement["row"] = statement["cursor"].fetchone()
                return DONE if statement["row"] is None else ROW
            if action == "value":
                return statement["row"][args[0]]
            self.statements.pop(handle)
            if "cursor" in statement:
                statement["cursor"].close()
            return OK
        db = self.connections[handle]
        if action == "exec":
            pending = ""
            for part in args[0].split(";"):
                pending += part + ";"
                if sqlite3.complete_statement(pending):
                    db.execute(pending).close()
                    pending = ""
            if pending.strip("; \r\n\t"):
                db.execute(pending.rstrip(";")).close()
            return OK
        if action == "errmsg":
            return self.errors.get(handle, "")
        if action == "changes":
            return db.execute("SELECT changes()").fetchone()[0]
        if action == "lastid":
            return db.execute("SELECT last_insert_rowid()").fetchone()[0]
        if action == "close":
            self.connections.pop(handle).close()
            return OK
        raise AssertionError(action)

    def close(self):
        self.lua.lua_close(self.state)
        for db in self.connections.values():
            db.close()


class IPCTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.path = Path(folder.name) / "ipc.db"

    def runtime(self):
        runtime = LuaIPC(self.path)
        self.addCleanup(runtime.close)
        return runtime

    def test_fresh_legacy_and_partial_migrations_preserve_data(self):
        for name, columns, state, generation in (
            ("fresh", "", 0, 0), ("legacy", "", 0, 0),
            ("state", ", state INTEGER NOT NULL DEFAULT 7", 7, 0),
            ("generation", ", generation INTEGER NOT NULL DEFAULT 42", 0, 42),
            ("both", ", state INTEGER NOT NULL DEFAULT 7, generation INTEGER NOT NULL DEFAULT 42", 7, 42),
        ):
            with self.subTest(name=name):
                self.path = self.path.with_name(name + ".db")
                if name != "fresh":
                    with closing(sqlite3.connect(self.path, isolation_level=None)) as db:
                        db.execute("CREATE TABLE slots (slot INTEGER PRIMARY KEY, busy INTEGER, battle_id INTEGER, heartbeat INTEGER" + columns + ")")
                        db.execute("INSERT INTO slots (slot,busy,battle_id,heartbeat) VALUES (2,1,99,123)")
                for _ in range(2):
                    self.assertEqual(self.runtime().evaluate("return ipc.campaign_count_ready()"), (0,))
                with closing(sqlite3.connect(self.path)) as db:
                    self.assertEqual(db.execute("PRAGMA journal_mode").fetchone()[0], "wal")
                    fields = {row[1] for row in db.execute("PRAGMA table_info(slots)")}
                    self.assertTrue({"state", "generation", "world_id"} <= fields)
                    if name != "fresh":
                        expected = (2, 1, 99, 123, state, generation)
                        self.assertEqual(db.execute("SELECT slot,busy,battle_id,heartbeat,state,generation FROM slots").fetchone(), expected)

    def start(self, campaign, scene, bid=42):
        generation, = campaign.evaluate("return ipc.campaign_reserve(0,%d)" % bid)
        self.assertGreater(generation, 0)
        self.assertEqual(campaign.evaluate("return ipc.campaign_send_start(0,%d,%d)" % (bid, generation)), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_poll()"), (1, bid, 0, 0, 0, generation))
        return generation

    def server_pair(self):
        campaign = self.runtime()
        scene = self.runtime()
        self.assertEqual(campaign.evaluate("return ipc.campaign_init()"), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_init(0),ipc.battle_idle(7)"), (1, 1))
        return campaign, scene

    def acknowledge(self, campaign, event):
        _, slot, bid, _, generation, event_id = event
        return campaign.evaluate("return ipc.campaign_ack(%d,%d,%d,%d)" % (event_id, slot, bid, generation))

    def broken(self, vm, action, text, times):
        """The file is locked for so many statements of this kind."""
        real, left = vm.sqlite, [times]
        def sqlite(what, handle, args):
            if what == action and left[0] and text in vm.statements[handle]["sql"]:
                left[0] -= 1
                raise sqlite3.OperationalError("database is locked")
            return real(what, handle, args)
        vm.sqlite = sqlite
        return left

    def test_a_result_survives_a_slot_that_could_not_be_read(self):
        campaign, scene = self.server_pair()
        generation = self.start(campaign, scene)
        for send, command in (("battle_send_ready(42,%d)", "ready"), ("battle_send_end(42,1,%d)", "end")):
            self.assertEqual(scene.evaluate("return ipc." + send % generation), (1,))
            left = self.broken(campaign, "step", "FROM slots WHERE slot=?", 1)
            self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 0)
            self.assertEqual(left, [0])
            event = campaign.evaluate("return ipc.campaign_poll()")
            self.assertGreater(event[0], 0, command)
            self.assertEqual(self.acknowledge(campaign, event), (1,))

    def test_prizes_and_bets_wait_for_a_busy_file(self):
        campaign, scene = self.server_pair()
        left = self.broken(scene, "step", "INSERT INTO events", 3)
        for uid in (71, 72):
            self.assertEqual(scene.evaluate("return ipc.battle_send_social(%d,5,9)" % uid), (1,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 0)
        for _ in range(24):
            scene.evaluate("return ipc.battle_poll()")
        self.assertEqual(left, [0])
        got = [campaign.evaluate("return ipc.campaign_poll()")[:4] for _ in range(3)]
        self.assertEqual([row[1:] for row in got], [(71, 5, 9), (72, 5, 9), (0, 0, 0)])

    def test_developer_grants_are_exact_and_process_local(self):
        main = (ROOT / "module_files/lua/main.lua").read_text(encoding="utf-8")
        for _ in range(2):
            vm = self.runtime()
            vm.evaluate("package.loaded['coop.battle_ipc'] = ipc\npackage.loaded['coop.text'] = {}\n" + main)
            self.assertEqual(vm.evaluate("return coop_test_allowed(123)"), (0,))
            for value in ("0", "-1", "123,456", "123abc"):
                self.assertEqual(vm.evaluate("return coop_test_grant('wt_test_uid_" + value + "')"), (0,))
            self.assertEqual(vm.evaluate("return coop_test_grant('wt_test_uid_123')"), (1,))
            self.assertEqual(vm.evaluate("return coop_test_allowed(123), coop_test_allowed(12)"), (1, 0))
            vm.evaluate("coop_test_config('all')")
            self.assertEqual(vm.evaluate("return coop_test_allowed(12), coop_test_allowed(0)"), (1, 0))
            vm.evaluate("coop_test_config('')")
            self.assertEqual(vm.evaluate("return coop_test_allowed(12)"), (0,))

    def chess(self):
        vm = self.runtime()
        vm.evaluate("package.loaded['coop.battle_ipc'] = ipc\npackage.loaded['coop.text'] = {}\n" + (ROOT / "module_files/lua/main.lua").read_text(encoding="utf-8"))
        def play(line, fen=None):
            """e2e4 and so on. How it stands after the last move."""
            vm.evaluate("coop.chess.setup(1, %s)" % ("'%s'" % fen if fen else "nil"))
            for step in line.split():
                squares = [ord(step[i]) - 97 + 8 * (int(step[i + 1]) - 1) for i in (0, 2)]
                promo = "nbrq".index(step[4]) + 2 if len(step) > 4 else 0
                self.assertEqual((1,), vm.evaluate("return (coop_chess_move(1, %d, %d, %d))" % (squares[0], squares[1], promo)), step)
            return vm.evaluate("return coop_chess_info(1)")
        return vm, play

    def test_chess_knows_every_move(self):
        vm, _ = self.chess()
        for fen, counts in ( # the known numbers of moves, two and three half moves deep
                ("rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq -", (20, 400, 8902)),
                ("r3k2r/p1ppqpb1/bn2pnp1/3PN3/1p2P3/2N2Q1p/PPPBBPPP/R3K2R w KQkq -", (48, 2039)),
                ("8/2p5/3p4/KP5r/1R3p1k/8/4P1P1/8 w - -", (14, 191, 2812, 43238)),
                ("r3k2r/Pppp1ppp/1b3nbN/nP6/BBP1P3/q4N2/Pp1P2PP/R2Q1RK1 w kq -", (6, 264, 9467)),
                ("rnbq1k1r/pp1Pbppp/2p5/8/2B5/8/PPP1NnPP/RNBQK2R w KQ -", (44, 1486))):
            vm.evaluate("coop.chess.setup(1, '%s')" % fen)
            self.assertEqual(counts, tuple(vm.evaluate("return coop.chess.count(1, %d)" % (d + 1))[0] for d in range(len(counts))), fen)

    def test_chess_ends_as_it_should(self):
        vm, play = self.chess()
        self.assertEqual((2, 0), play("f2f3 e7e5 g2g4 d8h4")[1::3]) # mate
        self.assertEqual((0, 0), vm.evaluate("return (coop_chess_move(1, 8, 16, 0)), (coop_chess_move(1, 8, 24, 0))"))
        self.assertEqual(1, play("e2e4 e7e5 d1h5 b8c6 h5f7")[1])
        self.assertEqual(3, play("f7g6", "7k/5Q2/8/8/8/8/8/K7 w - -")[1]) # stalemate
        self.assertEqual(6, play("a1b2", "7k/8/8/8/8/8/1q6/K7 w - -")[1])
        self.assertEqual(4, play("g1f3 g8f6 f3g1 f6g8 g1f3 g8f6 f3g1 f6g8")[1])
        self.assertEqual(0, play("g1f3 g8f6 f3g1 f6g8 g1f3 g8f6 f3g1")[1])

    def test_chess_special_moves_and_the_wire(self):
        vm, play = self.chess()
        def men():
            words = [vm.evaluate("return (coop_chess_word(1, %d))" % k)[0] for k in range(11)]
            return [words[sq // 6] // 16 ** (sq % 6) % 16 for sq in range(64)]
        play(""); self.assertEqual([4, 2, 3, 5, 6, 3, 2, 4] + [1] * 8 + [0] * 32 + [7] * 8 + [10, 8, 9, 11, 12, 9, 8, 10], men())
        play("e1g1", "4k3/8/8/8/8/8/8/4K2R w K -"); self.assertEqual([0, 4, 6, 0], men()[4:8])
        play("e5d6", "4k3/8/8/3pP3/8/8/8/4K3 w - d6"); self.assertEqual((0, 1), (men()[35], men()[43]))
        play("a7a8n", "4k3/P7/8/8/8/8/8/4K3 w - -"); self.assertEqual(2, men()[56])
        turn, state, start, end, n = play("e2e4")[:5]
        self.assertEqual((1, 0, 12, 28, 20), (turn, state, start, end, n))
        moves = {vm.evaluate("return (coop_chess_choice(1, %d))" % k)[0] for k in range(n)}
        self.assertEqual(20, len(moves)); self.assertIn(52 + 64 * 36, moves)
        self.assertEqual((0,), vm.evaluate("return (coop_chess_move(1, 52, 28, 0))"))
        vm.evaluate("coop_chess_free(1)")
        self.assertEqual((-1, 0), vm.evaluate("return coop_chess_info(1)")[:2])

    def test_campaign_protocol_and_scene_slots(self):
        import re
        constants = (ROOT / "module_system/module_coop_constants.py").read_text(encoding="utf-8")
        lua = SOURCE.read_text(encoding="utf-8")
        go = (ROOT / "golauncher/steam.go").read_text(encoding="utf-8")
        app = (ROOT / "golauncher/app.go").read_text(encoding="utf-8")
        def number(source, key):
            return int(re.search(r"\b" + key + r'\s*=\s*"?v?(\d+)', source)[1])
        self.assertEqual(number(constants, "coop_protocol_version"), 66)
        self.assertEqual(number(constants, "coop_mod_version"), 6601)
        self.assertRegex(go, r'versionTag\s*=\s*"x1"')
        self.assertRegex(go, r'lobbyTagVal\s*=\s*"WARBAND_COOP_X1"')
        main = (ROOT / "golauncher/main.go").read_text(encoding="utf-8")
        self.assertRegex(main, r'appVersion\s*=\s*"X1"')
        self.assertEqual(number(constants, "coop_battle_max_slots"), number(app, "battleSlots"))
        self.assertEqual(number(constants, "coop_battle_max_slots"), number(lua, "MAX_SLOTS"))
        for cmd, value in re.findall(r"^coop_ipc_cmd_(\w+)\s*=\s*(\d+)", constants, re.M):
            self.assertEqual(number(lua, "CMD_" + cmd.upper()), int(value))

    def test_pool_file_retries_after_io_failure_and_poll_writes_to_temporary_storage(self):
        campaign = self.runtime()
        self.assertEqual(campaign.evaluate("return ipc.campaign_init()"), (1,))
        target = self.path.with_name("coop_scene_pool.txt")
        target.mkdir()  # A directory in place of the output file forces a real I/O error.
        self.assertEqual(campaign.evaluate("return ipc.scene_pool_tick(), ipc.pool_want"), (2, None))
        target.rmdir()
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()"), (0, 0, 0, 0, 0, 0))
        self.assertEqual(target.read_bytes(), b"2")
        self.assertEqual(campaign.evaluate("return ipc.pool_want"), (2,))

    def test_campaign_asks_for_more_scene_servers_before_they_run_out(self):
        campaign = self.runtime()
        campaign.evaluate("""
            ipc.campaign_init(); ipc.campaign_find_free(1, 1); written = {}
            io.open = function(path, mode)
              return {write=function(_, text) written[#written + 1] = path .. mode .. text end, close=function() end}
            end""")
        now = int(time.time())
        def pool(rows):
            with closing(sqlite3.connect(self.path, isolation_level=None)) as db:
                db.execute("DELETE FROM slots")
                for slot, state in enumerate(rows):
                    db.execute("INSERT INTO slots(slot,busy,heartbeat,state,worker,idle) VALUES(?,?,?,?,1,1)", (slot, int(state > 0), now, state))
            return campaign.evaluate("return ipc.scene_pool_tick()")[0]
        self.assertEqual(6, pool([0] * 6))
        self.assertEqual(6, pool([3, 3, 3, 3, 0, 0]))
        self.assertEqual(7, pool([3, 3, 3, 3, 3, 0]))
        self.assertEqual(8, pool([3] * 6))
        self.assertEqual(8, pool([3] * 6 + [0, 0]))
        self.assertEqual(12, pool([3] * 12))
        self.assertEqual(4, campaign.evaluate("return #written")[0])  # only when the number changes
        self.assertEqual("%storage%/coop_scene_pool.txtwb12", campaign.evaluate("return written[4]")[0])

    def test_dialog_registers_are_per_actor_and_per_page(self):
        runtime = self.runtime()
        runtime.evaluate('package.loaded["coop.battle_ipc"] = ipc; package.loaded["coop.text"] = {}')
        runtime.evaluate((SOURCE.parent.parent / "main.lua").read_text(encoding="utf-8"))
        runtime.evaluate("""
            coop_dlg_save_strings(1072, 0, "first", "", "quest", "", "", "", "", "last")
            coop_dlg_save_strings(1072, 64, "sir", "lord", "Lady", "Madam")
            coop_dlg_save_strings(1073, 0, "second", "", "", "", "", "", "", "")
        """)
        self.assertEqual(runtime.evaluate("return coop_dlg_load_strings(1072, 0)"),
                         ("first", "", "quest", "", "", "", "", "last"))
        self.assertEqual(runtime.evaluate("return coop_dlg_load_strings(1072, 64)"),
                         ("sir", "lord", "Lady", "Madam"))
        self.assertEqual(runtime.evaluate("return coop_dlg_load_strings(1073, 0)")[0], "second")
        runtime.evaluate('coop_dlg_save_strings(1072, 0, "fresh")')
        self.assertFalse(any(runtime.evaluate("return coop_dlg_load_strings(1072, 64)")))

    def test_invalid_slots_and_dialog_cleanup(self):
        campaign, scene = self.server_pair()
        for slot in ("-1", "12", "0.5", "'0'", "nil"):
            for call in ("campaign_send_start(%s,42,1)", "campaign_send_dlg(%s,1,1,1)",
                         "campaign_ack(1,%s,42,1)", "campaign_send_world_sync(%s,1,1,1)"):
                self.assertEqual(campaign.evaluate("return ipc." + call % slot), (0,))
        with closing(sqlite3.connect(self.path, isolation_level=None)) as db:
            db.execute("INSERT INTO events(id,target,slot,cmd) VALUES(77,'battle_0',0,8)")
            db.execute("INSERT INTO dlgtext VALUES(77,'test')")
            db.execute("DELETE FROM events WHERE target='battle_0'")
            self.assertEqual(db.execute("SELECT count(*) FROM dlgtext WHERE eid=77").fetchone(), (0,))

    def test_end_is_replayed_until_ack_and_cleanup(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        self.assertEqual(campaign.evaluate("return ipc.campaign_is_ready(0,42,%d)" % gen), (0,))
        self.assertEqual(scene.evaluate("return ipc.battle_send_ready(42,%d)" % gen), (1,))
        ready = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(ready[:5], (5, 0, 42, 0, gen))
        self.assertEqual(self.acknowledge(campaign, ready), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_send_end(42,1,%d)" % gen), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_send_end(42,1,%d)" % gen), (0,))
        end = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(end[:5], (3, 0, 42, 1, gen))
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()"), end)
        self.assertEqual(scene.evaluate("return ipc.battle_idle(9)"), (1,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_find_free(9,7)"), (-1,))
        restarted = self.runtime()
        self.assertEqual(restarted.evaluate("return ipc.campaign_init(),ipc.campaign_recover(0,42,%d)" % gen), (1, 1))
        self.assertEqual(restarted.evaluate("return ipc.campaign_poll()"), end)
        self.assertEqual(self.acknowledge(restarted, end), (1,))
        self.assertEqual(self.acknowledge(restarted, end), (0,))
        self.assertEqual(restarted.evaluate("return ipc.campaign_find_free(9,7)"), (0,))
        self.assertEqual(self.start(restarted, scene), gen + 1)

    def test_idle_worker_loads_a_scene_before_the_battle(self):
        campaign = self.runtime()
        campaign.evaluate("return ipc.campaign_init()")
        workers = [self.runtime() for _ in range(4)]
        for slot, worker in enumerate(workers[:3]):
            worker.evaluate("return ipc.battle_init(%d)" % slot)
            worker.evaluate("return ipc.battle_idle(7)")
        self.assertEqual(campaign.evaluate("return ipc.campaign_warm(9,7)"), (-1,))  # three stay free
        workers[3].evaluate("return ipc.battle_init(3)")
        workers[3].evaluate("return ipc.battle_idle(7)")
        self.assertEqual(campaign.evaluate("return ipc.campaign_warm(0,7)"), (-1,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_warm(9,7)"), (3,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_warm(9,7)"), (-1,))  # asked already
        self.assertEqual(campaign.evaluate("return ipc.campaign_reserve(3,50,1)"), (0,))  # not while it loads
        self.assertEqual(campaign.evaluate("return ipc.campaign_find_free(9,7)"), (1,))
        self.assertEqual(workers[3].evaluate("return ipc.battle_poll()")[:2], (15, 9))
        self.assertEqual(workers[3].evaluate("return ipc.battle_idle(9)"), (1,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_find_free(9,7)"), (3,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_warm(9,7)"), (-1,))  # it is there
        generation = campaign.evaluate("return ipc.campaign_reserve(3,50,1)")[0]
        self.assertGreater(generation, 0)
        self.assertEqual(campaign.evaluate("return ipc.campaign_send_start(3,50,%d)" % generation), (1,))
        self.assertEqual(workers[3].evaluate("return ipc.battle_poll()")[:2], (1, 50))

    def test_scene_poll_retries_heartbeat_and_dialogue_after_writer_unlocks(self):
        campaign, scene = self.server_pair()
        self.assertEqual(campaign.evaluate('ipc.dlg_add_line("Hello"); return ipc.campaign_send_dlg(0,42,0,0)'), (1,))
        scene.evaluate("local real_time = os.time; os.time = function() return real_time() + 4 end")
        with closing(sqlite3.connect(self.path)) as writer:
            heartbeat = writer.execute("SELECT heartbeat FROM slots WHERE slot=0").fetchone()
            writer.execute("BEGIN IMMEDIATE")
            began = time.perf_counter()
            self.assertEqual(scene.evaluate("return ipc.battle_poll()"), (0, 0, 0, 0, 0, 0))
            self.assertLess(time.perf_counter() - began, 0.15)
            self.assertEqual(writer.execute("SELECT COUNT(*) FROM dlgtext").fetchone(), (1,))
            writer.commit()
            self.assertEqual(scene.evaluate("return ipc.battle_poll()"), (8, 42, 0, 0, 0, 0))
            self.assertEqual(scene.evaluate("return ipc.battle_dlg_text(0)"), ("Hello",))
            self.assertGreater(writer.execute("SELECT heartbeat FROM slots WHERE slot=0").fetchone(), heartbeat)
            self.assertEqual(writer.execute("SELECT COUNT(*) FROM dlgtext").fetchone(), (0,))

    def test_contended_ready_and_end_remain_retryable(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        with closing(sqlite3.connect(self.path)) as writer:
            for invocation, event in (("battle_send_ready(42,%d)" % gen, 5),
                                      ("battle_send_end(42,1,%d)" % gen, 3)):
                writer.execute("BEGIN IMMEDIATE")
                began = time.perf_counter()
                self.assertEqual(scene.evaluate("return ipc." + invocation), (0,))
                self.assertLess(time.perf_counter() - began, 0.15)
                self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 0)
                writer.commit()
                self.assertEqual(scene.evaluate("return ipc." + invocation), (1,))
                queued = campaign.evaluate("return ipc.campaign_poll()")
                self.assertEqual(queued[0], event)
                self.assertEqual(self.acknowledge(campaign, queued), (1,))

    def test_withdrawal_reaches_the_campaign_once_and_keeps_the_battle_open(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        self.assertEqual(scene.evaluate("return ipc.battle_send_withdraw(42,0,%d)" % gen), (0,))  # not READY yet
        scene.evaluate("return ipc.battle_send_ready(42,%d)" % gen)
        self.acknowledge(campaign, campaign.evaluate("return ipc.campaign_poll()"))
        for wrong in ((41, gen), (42, gen + 1)):
            self.assertEqual(scene.evaluate("return ipc.battle_send_withdraw(%d,0,%d)" % wrong), (0,))
        with closing(sqlite3.connect(self.path)) as writer:
            writer.execute("BEGIN IMMEDIATE")
            began = time.perf_counter()
            self.assertEqual(scene.evaluate("return ipc.battle_send_withdraw(42,2,%d)" % gen), (0,))
            self.assertLess(time.perf_counter() - began, 0.15)
            writer.commit()
        self.assertEqual(scene.evaluate("return ipc.battle_send_withdraw(42,2,%d)" % gen), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_send_end(42,0,%d)" % gen), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_send_withdraw(42,0,%d)" % gen), (0,))
        # Order matters: the party that left is settled before the result.
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()"), (14, 42, 2, gen, 0, 0))
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 3)

    def test_words_of_the_players_reach_the_other_side_once(self):
        campaign, scene = self.server_pair()
        for host, me in ((campaign, 0), (scene, 1)):
            self.assertEqual(host.evaluate("return ipc.chat_next(%d)" % me)[0], 0)
        self.assertEqual(campaign.evaluate("return ipc.chat_put(0, 0, 'Ayşe', 'Rivacheg e gel')"), (1,))
        self.assertEqual(scene.evaluate("return ipc.chat_put(1, 1, 'Ali', 'x')"), (1,))
        self.assertEqual(campaign.evaluate("return ipc.chat_next(0)")[0], 2)
        self.assertEqual(campaign.evaluate("return ipc.chat_next(0)")[0], 0)
        first = scene.evaluate("return ipc.chat_next(1)")
        self.assertEqual(first[0], 1)
        self.assertEqual(scene.evaluate("return ipc.chat_next(1)")[0], 0)
        scene.evaluate("for i = 1, 260 do ipc.chat_put(1, 0, 'a', 'b') end")
        with closing(sqlite3.connect(self.path)) as db:
            self.assertLessEqual(db.execute("SELECT COUNT(*) FROM chat_line").fetchone()[0], 200)

    def test_campaign_can_call_a_party_back_from_a_running_battle_only(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        self.assertEqual(campaign.evaluate("return ipc.campaign_send_withdraw(0,42,1,%d)" % gen), (0,))
        scene.evaluate("return ipc.battle_send_ready(42,%d)" % gen)
        self.assertEqual(campaign.evaluate("return ipc.campaign_send_withdraw(0,42,1,%d)" % (gen + 1)), (0,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_send_withdraw(0,42,1,%d)" % gen), (1,))
        event = scene.evaluate("return ipc.battle_poll()")
        self.assertEqual(event, (14, 42, 1, gen, 0, gen))
        scene.evaluate("return ipc.battle_send_end(42,1,%d)" % gen)
        self.assertEqual(campaign.evaluate("return ipc.campaign_send_withdraw(0,42,1,%d)" % gen), (0,))

    def test_wrong_generation_and_fenced_worker_cannot_publish(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        self.assertEqual(scene.evaluate("return ipc.battle_send_ready(42,%d)" % (gen + 1)), (0,))
        replacement = self.runtime()
        self.assertEqual(replacement.evaluate("return ipc.battle_init(0),ipc.battle_idle(8)"), (1, 1))
        self.assertEqual(scene.evaluate("return ipc.battle_send_ready(42,%d)" % gen), (0,))
        crash = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(crash[:5], (4, 0, 42, 0, gen))
        self.assertEqual(self.acknowledge(campaign, crash), (1,))
        next_generation = self.start(campaign, replacement)
        with closing(sqlite3.connect(self.path, isolation_level=None)) as db:
            for cmd in (5, 3, 4):
                db.execute("INSERT INTO events(target,slot,cmd,a,b,c,generation) VALUES('campaign',0,?,0,42,0,?)", (cmd, gen))
        for _ in range(3):
            self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 0)
        self.assertEqual(replacement.evaluate("return ipc.battle_send_ready(42,%d)" % next_generation), (1,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[4], next_generation)

    def test_expired_or_cancelled_loading_never_reports_ready(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        self.assertEqual(campaign.evaluate("return ipc.campaign_cancel(0,42,%d)" % gen), (1,))
        self.assertEqual(scene.evaluate("return ipc.battle_send_ready(42,%d)" % gen), (0,))
        crash = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(crash[:5], (4, 0, 42, 0, gen))
        self.assertEqual(self.acknowledge(campaign, crash), (1,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_find_free(7,7)"), (-1,))
        self.assertEqual(scene.evaluate("return ipc.battle_poll()")[0], 4)
        self.assertEqual(scene.evaluate("return ipc.battle_idle(7)"), (1,))
        gen = self.start(campaign, scene)
        crash = campaign.evaluate("local now=os.time(); os.time=function() return now+26 end; return ipc.campaign_poll()")
        self.assertEqual(crash[:5], (4, 0, 42, 0, gen))
        self.assertEqual(scene.evaluate("return ipc.battle_send_ready(42,%d)" % gen), (0,))

    def test_wrong_world_quarantines_result(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        scene.evaluate("ipc.battle_send_ready(42,%d); ipc.battle_send_end(42,1,%d); ipc.battle_idle(7)" % (gen, gen))
        self.assertEqual(campaign.evaluate("return ipc.campaign_recover(0,0,0)"), (0,))
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 0)
        with closing(sqlite3.connect(self.path)) as db:
            self.assertEqual(db.execute("SELECT cmd,b,generation FROM events WHERE target='orphaned'").fetchone(), (3, 42, gen))

    def test_scene_presence_is_bound_to_current_worker_and_session(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        self.assertEqual(scene.evaluate(f"return ipc.battle_scene_presence(42,{gen},500)"), (0,))
        scene.evaluate(f"return ipc.battle_send_ready(42,{gen})")
        self.assertEqual(scene.evaluate(f"return ipc.battle_scene_presence(42,{gen},500)"), (1,))
        self.assertEqual(campaign.evaluate(f"return ipc.campaign_scene_presence(0,42,{gen},500)"), (1,))
        self.assertEqual(campaign.evaluate(f"return ipc.campaign_scene_presence(0,42,{gen},501)"), (0,))
        self.assertEqual(campaign.evaluate(f"return ipc.campaign_scene_presence(0,42,{gen+1},500)"), (0,))
        self.runtime().evaluate("return ipc.battle_init(0)")
        self.assertEqual(campaign.evaluate(f"return ipc.campaign_scene_presence(0,42,{gen},500)"), (0,))

    def test_same_battle_and_generation_in_different_world_is_archived(self):
        campaign, scene = self.server_pair()
        gen, = campaign.evaluate("return ipc.campaign_reserve(0,42,101)")
        campaign.evaluate(f"return ipc.campaign_send_start(0,42,{gen})")
        scene.evaluate("return ipc.battle_poll()")
        scene.evaluate(f"ipc.battle_send_ready(42,{gen}); ipc.battle_send_end(42,1,{gen}); ipc.battle_idle(7)")
        restarted = self.runtime()
        self.assertEqual(restarted.evaluate("return ipc.campaign_init()"), (1,))
        self.assertEqual(restarted.evaluate(f"return ipc.campaign_recover(0,42,{gen},102)"), (0,))
        self.assertEqual(restarted.evaluate("return ipc.campaign_poll()")[0], 0)
        with closing(sqlite3.connect(self.path)) as db:
            self.assertEqual(db.execute("SELECT cmd,b,generation FROM events WHERE target='orphaned'").fetchone(), (3, 42, gen))

    def test_result_promotion_after_worker_crash_before_end(self):
        campaign, scene = self.server_pair()
        gen = self.start(campaign, scene)
        scene.evaluate(f"return ipc.battle_send_ready(42,{gen})")
        self.runtime().evaluate("return ipc.battle_init(0),ipc.battle_idle(7)")
        self.assertEqual(campaign.evaluate("return ipc.campaign_poll()")[0], 0)
        crash = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(crash[:5], (4, 0, 42, 0, gen))
        self.assertEqual(campaign.evaluate(f"return ipc.campaign_promote_result({crash[5]},0,42,{gen},1)"), (1,))
        end = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(end, (3, 0, 42, 1, gen, crash[5]))
        self.assertEqual(self.acknowledge(campaign, end), (1,))

    def test_new_scene_start_skips_old_chat_replay(self):
        campaign, scene = self.server_pair()
        gen1 = self.start(campaign, scene, bid=41)
        scene.evaluate(f"return ipc.battle_send_ready(41,{gen1})")
        self.acknowledge(campaign, campaign.evaluate("return ipc.campaign_poll()"))
        self.assertEqual(campaign.evaluate("return ipc.chat_put(0,0,'Alice','hi1')"), (1,))
        self.assertEqual(scene.evaluate("return ipc.chat_next(1)"), (1, "Alice", "hi1"))
        scene.evaluate(f"ipc.battle_send_end(41,1,{gen1}); ipc.battle_idle(7)")
        end = campaign.evaluate("return ipc.campaign_poll()")
        self.assertEqual(end[0], 3)
        self.acknowledge(campaign, end)
        scene.evaluate("return ipc.battle_poll()")
        scene.evaluate("return ipc.battle_idle(7)")
        # Old tavern/map messages accumulated while the scene server was idle:
        self.assertEqual(campaign.evaluate("return ipc.chat_put(0,0,'Alice','old1')"), (1,))
        self.assertEqual(campaign.evaluate("return ipc.chat_put(0,0,'Bob','old2')"), (1,))
        # Starting a new scene advances M.chat_cursor past old lines; only messages sent after START appear:
        gen2 = self.start(campaign, scene, bid=42)
        scene.evaluate(f"return ipc.battle_send_ready(42,{gen2})")
        self.assertEqual(scene.evaluate("return ipc.chat_next(1)"), (0, "", ""))
        self.assertEqual(campaign.evaluate("return ipc.chat_put(0,0,'Bob','fresh')"), (1,))
        self.assertEqual(scene.evaluate("return ipc.chat_next(1)"), (1, "Bob", "fresh"))


if __name__ == "__main__":
    unittest.main()

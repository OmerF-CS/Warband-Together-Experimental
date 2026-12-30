# Warband Together: No Limit (Experimental X1)

X1 is a separate experimental build based on [Warband Together v66](https://github.com/OmerF-CS/Warband-Together/commit/44f0d1a6b8503072c7161f6657ec280c2f6f4b83). It has its own module, launcher, saves, lobby discovery and local build. No Experimental Steam Workshop item has been published.

**Start a new X1 world.** Do not copy stable saves or install over the stable module. X1 keeps the 16-player limit, the Native world simulation and the host's scene servers. The 32–64 workloads are simulations. The remote tavern experiment runs separately in a private WSE2 test harness. Normal worlds still host all scenes locally.

- [Remote tavern experiment and measurements (Turkish)](docs/UZAK_HAN.md)
- [X1 test report (Turkish)](docs/X1_TEST_RAPORU.md)
- [Inherited controls](docs/CONTROLS_AND_FEATURES.md)
- [Protocol and X1 identity](docs/PROTOCOL.md)

> **Creator:** OmerF-CS  
> **License:** [CC BY-NC-SA 4.0](LICENSE) — Free to use, share, and adapt for non-commercial projects and mods as long as you credit **OmerF-CS** and link back to this repository. Commercial use requires prior written permission.

---

## Features inherited from v66

- **Shared Calradia Campaign Map:** Players roam the same live world simultaneously with persistent parties, inventories, companions, enterprises, fiefs, diplomacy, and kingdoms — supporting up to 16 online slots and up to 64 registered characters per world via a validated in-save archive (`module_coop_v60.py`).
- **Real Map Speed Control:** Keys `0` (pause), `1` (1x), `2` (2x), and `3` (3x) above the letters keep parties, days, and wages synchronized across host and guests, automatically returning to `1x` whenever any player enters a battle, tavern, or castle (`module_coop_v61.py`).
- **Flexible Character Starts & World Modes:** Begin as an adventurer (with Native starting attribute/skill/weapon points), take over a king's throne or a lord's fiefs and army, or spawn beside a friend on the map (`module_coop_v58.py`). Choose between Native Calradia, **Chaos** (all 22 towns as separate warring kingdoms, `module_coop_v56.py`), or **Six Kingdoms at War**.
- **Native Encounters & Shared Quests:** Lords, kings, and bandits only join a battle from nearby, parties have to meet on the map to talk or fight, NPCs talk as in Native, shared battle quests count for every player who holds them, and brawls in taverns and villages are fought on the spot with friends able to help (`module_coop_battle.py`).
- **Dedicated Battle & Siege Server Pool:** Field battles, sieges (with disconnect handover, `module_coop_v59.py`), bandit lairs, 64-fighter tournaments, arena duels, tavern scenes, and lord's halls run concurrently on background WSE2 scene servers coordinated via SQLite WAL IPC (`module_files/lua/`).
- **Taverns, Social Features & Polish:** Real 3D tavern chess table with betting (`F10`, `module_coop_v56b.py`), sitting/drinking/arm-wrestling/weddings, `F1` battle flag orders, 3D armor sync across scenes, persistent caravan trade, direct Guild Master / Village Elder menu talks, and a clean scene-transition loading picture (`Resource/coop_ui.brf`).
- **Voice Chat in Scenes (experimental, off by default):** Players near each other in battles, taverns, castles, villages and towns can talk, quieter with distance (not on the map). The voice travels between launchers over the existing Steam connection (`golauncher/voice.go`); turn it on in the launcher settings, the microphone key (`F11` by default) can be changed there.
- **IP-Hidden Steam SDR Networking:** The pure-Go launcher (`golauncher/`) connects players over Steam Lobbies and Steam Networking Messages (SDR relay) — no VPN, no Hamachi, no port forwarding, and player IP addresses remain hidden by default (direct connection is opt-in and off by default).
- **Cross-Language Support & Merged Fonts:** 8 in-game languages (`EN`, `TR`, `ZH-Hans`, `RU`, `DE`, `PL`, `FR`, `ES`) plus Portuguese (`PT`) in the launcher. Every player sees menus, talks, town descriptions, and companion stories in their own language regardless of the host's language, with merged Western/Chinese/Turkish/Cyrillic fonts (`golauncher/fonts.go`, `module_files/lua/coop/text.lua`). *(Native does not ship Russian language files, so original Native lines stay English in Russian.)*

---

## Repository Layout

| Directory | Contents |
|---|---|
| `module_system/` | Warband Module System + `module_coop_*.py` co-op campaign & battle scripts, plus the `variables.txt` savegame compatibility seed |
| `module_files/` | WSE2 Lua IPC & translation modules (`lua/`), multi-language CSVs (`languages/`), `module.ini`, custom BRF/audio assets (`Resource/`, `Sounds/`), and server config templates |
| `golauncher/` | Pure-Go (`go 1.24`, stdlib-only) desktop launcher, Steam SDR tunnel, WSE2 binary patcher, font merger, and web UI (`ui/`) |
| `tools/` | Build, validation (`validate_release.py`), localization generator (`make_languages.py`), and automated Python/Lua/WSE2 test suites |
| `docs/` | Protocol specification (`PROTOCOL.md`), changelog (`CHANGELOG.md`), Native feature matrix, and combat architecture docs |

Compiled output, local game assets, test worlds, logs and packages stay outside Git.

## Building and testing on Windows

Use a separate checkout of the experimental branch. Install Python 2.7 for Module System, Python 3.10+ for validation, Go 1.24+, Warband 1.174 and WSE2 1.1.5.8. With Python 3 on PATH, run the following from the repository root in PowerShell.

    $env:WARBAND_DIR = 'C:\Program Files (x86)\Steam\steamapps\common\MountBlade Warband'
    .\tools\run_all_tests.bat all --with-runtime

Set PYTHON27 to the Python 2.7 executable if it is outside the standard user installation. The build copies the pinned variable seed, rewrites the export directory only in staging, verifies the generated IDs, builds the launcher and validates the local ZIP under build/release-*. The runtime smoke test uses fresh module names and test saves. Legacy scripts for direct deployment, cleanup and packaging are disabled.

The local package uses CoopCampaignXLauncher.exe. Its destination is Modules/CoopCampaignX. The launcher reads settings from %APPDATA%/WarbandCoopCampaignX. Run only one edition at a time because game ports are shared. The WSE2 game language preference is common to the engine. Do not use the stable Workshop item for this build.

## Porting to Other Mods

> **Note for players:** You cannot drag-and-drop this mod onto another mod's folder (such as Gekokujo, Diplomacy, Floris, etc.). Warband mods ship standalone compiled files and do not stack.

**Mod developers** are welcome to use this repository as a foundation to bring co-op campaign support to their own mods or other open-source Warband mods:

- **Reusable core infrastructure:**
  - `golauncher/` — IP-hidden Steam SDR relay tunnel, lobby handling, world rules, font merging, and battle server pool management
  - `module_files/lua/` — WSE2 campaign ↔ scene server SQLite IPC bridge and cross-language client translation
  - Player party pool (`p_coop_player_00..15`), in-save archive (`trp_coop_archive_00..47`), network message protocol, synchronization, captivity/trading, and shared battle flow architecture
- **Per-mod porting work required:**
  - You must have the target mod's **Module System (`.py`) source code**.
  - The target mod's map, faction/center/troop/item ranges, custom menus, dialogs, and custom mechanics must be integrated with `module_coop_*.py`.

---

## License & Attribution

Original co-op scripts, Go launcher, Lua IPC & translation modules, localization tooling, and custom assets are created by **OmerF-CS** and licensed under **[CC BY-NC-SA 4.0](LICENSE)**.

Third-party components (Mount & Blade: Warband Native Module System, WSE2, Steamworks SDK, Go standard library) retain their respective licenses; see [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).

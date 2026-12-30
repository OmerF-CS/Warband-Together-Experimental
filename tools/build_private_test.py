"""Build and package a manual test without bundling installed game assets."""
import argparse
import hashlib
import json
import re
import zipfile
from datetime import datetime
from pathlib import Path

from test_coop_native_economy import verify_indexes
from validate_release import ROOT, MODULE, build, go_validation, python27, python_test, run, source_hashes, validate_layout, compatibility_id


COMPILED = """
actions conversation dialog_states factions game_variables info_pages item_kinds1
map_icons menus meshes mission_templates music particle_systems parties party_templates
postfx presentations quests quick_strings scene_props scenes scripts simple_triggers
skills skins sounds strings tableau_materials triggers troops variables
""".split()
PROJECT = """
CoopCampaignXLauncher.exe module.ini module_config.ini client/rgl_config.ini
languages/tr/game_menus.csv languages/tr/quick_strings.csv languages/tr/strings.csv
languages/cns/z_coop.csv languages/ru/z_coop.csv languages/de/z_coop.csv languages/pl/z_coop.csv languages/fr/z_coop.csv languages/es/z_coop.csv lua/main.lua lua/coop/battle_ipc.lua lua/coop/text.lua
server/campaign.txt server/server_config.ini server/battle_0.txt server/battle_1.txt
server/battle_config_0.ini server/battle_config_1.ini server/migrations/001_v17_fsm_txlog.sql
""".split()


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


if __name__ == "__main__":
    raise SystemExit("X1: use tools/run_all_tests.bat all")

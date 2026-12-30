# -*- coding: utf-8 -*-
"""
Co-op Campaign — Hizli ve Sade Gecis Yoneticisi (v18)

Gecis baslangic/bitis anlarini 15ms araliginda loglardan izler;
sahne veya harita basladigi anda bekleme yapmadan akisi serbest birakir.

Kullanim:
    python coop_transition_overlay.py --warband-dir "C:\Program Files (x86)\Steam\steamapps\common\MountBlade Warband"
"""

import argparse
import glob
import os
import threading
import time


def latest_client_log(warband_dir):
    patterns = [
        os.path.join(warband_dir, "rgl_coopx_log*.txt"),
        os.path.join(warband_dir, "Modules", "CoopCampaignX", "client", "rgl_coopx_log*.txt"),
    ]
    files = []
    for pat in patterns:
        files.extend(glob.glob(pat))
    if not files:
        return None
    return max(files, key=lambda p: os.path.getmtime(p))


class FastTransitionWatcher:
    """Istemci loglarini hizli izleyip gecis baslangic/bitis anlarini aninda takip eder."""

    def __init__(self, warband_dir, settle_sec=0.01):
        self.warband_dir = os.path.abspath(warband_dir)
        self.settle_sec = settle_sec
        self._stop = threading.Event()
        self._lock = threading.Lock()
        self._in_transition = False
        self._transition_since = 0.0
        self._last_stage = "idle"
        self._thread = None

    def _mark_start(self, stage):
        now = time.monotonic()
        with self._lock:
            if not self._in_transition:
                self._transition_since = now
            self._in_transition = True
            self._last_stage = stage

    def _mark_done(self, stage):
        with self._lock:
            self._in_transition = False
            self._last_stage = stage

    def _watch_loop(self):
        cur_path = None
        cur_pos = 0
        saw_first_game = False
        while not self._stop.is_set():
            p = latest_client_log(self.warband_dir)
            if p != cur_path and p is not None:
                cur_path = p
                try:
                    cur_pos = os.path.getsize(cur_path)
                except OSError:
                    cur_pos = 0
            if cur_path and os.path.isfile(cur_path):
                try:
                    size = os.path.getsize(cur_path)
                    if size < cur_pos:
                        cur_pos = 0
                    if size > cur_pos:
                        with open(cur_path, "r", encoding="utf-8", errors="replace") as f:
                            f.seek(cur_pos)
                            lines = f.readlines()
                            cur_pos = f.tell()
                        for line in lines:
                            if "Creating game..." in line:
                                if saw_first_game:
                                    self._mark_start("connecting")
                                saw_first_game = True
                            elif "Loading map..." in line and saw_first_game:
                                self._mark_start("loading_scene")
                            elif "Starting map " in line:
                                if self.settle_sec > 0:
                                    time.sleep(self.settle_sec)
                                self._mark_done("in_scene")
                            elif "Launching game..." in line and saw_first_game:
                                if self.settle_sec > 0:
                                    time.sleep(self.settle_sec)
                                self._mark_done("on_map")
                            elif "Exiting..." in line:
                                self._mark_done("exited")
                except OSError:
                    pass
            time.sleep(0.015)

    def start(self):
        self._thread = threading.Thread(target=self._watch_loop, daemon=True)
        self._thread.start()

    def run_forever(self):
        self.start()
        while not self._stop.is_set():
            time.sleep(0.25)

    def stop(self):
        self._stop.set()


def main():
    parser = argparse.ArgumentParser(description="CoopCampaignX hizli gecis izleyici (v18)")
    parser.add_argument(
        "--warband-dir",
        default=r"C:\Program Files (x86)\Steam\steamapps\common\MountBlade Warband",
        help="Mount&Blade Warband ana klasoru",
    )
    args = parser.parse_args()
    print("[COOP-FAST] Hizli gecis akisi aktif (v18):", args.warband_dir)
    watcher = FastTransitionWatcher(args.warband_dir)
    try:
        watcher.run_forever()
    except KeyboardInterrupt:
        watcher.stop()


if __name__ == "__main__":
    main()

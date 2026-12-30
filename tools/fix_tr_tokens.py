# -*- coding: utf-8 -*-
# Turkce metinlerdeki "UNRECOGNIZED TOKEN <.e>" / "<'nin>" yazilarini temizler: {.e} -> 'e, {'nin} -> 'nin
# Oyunun ve Native'in dosyalari yalniz okunur. Duzeltilen satirlar Modules\\CoopCampaignX\\languages\\tr altina yazilir
# (oyun once bu klasore bakar), bu yuzden Native'den gelen menu, gorev ve diyaloglar da kapsanir.
# Baslatici (golauncher/files.go, cleanTurkishTexts) ayni isi her acilista kendisi yapar. Bu betik elle denemek icindir:
#   python fix_tr_tokens.py "C:\\Program Files (x86)\\Steam\\steamapps\\common\\MountBlade Warband"
import os
import re
import sys

TOKEN_RE = re.compile(u"['\u2019]?\\{[.'\u2019]([^\\s{}/?:]*)\\}")


def clean(text):
    return TOKEN_RE.sub(lambda m: "'" + m.group(1) if m.group(1) else "", text)


def read(path):
    if not os.path.isfile(path):
        return None
    with open(path, "rb") as f:
        raw = f.read()
    try:
        return raw.decode("utf-8-sig")
    except UnicodeDecodeError:
        return None


def names(folder):
    return [n.lower() for n in os.listdir(folder) if n.lower().endswith(".csv")] if os.path.isdir(folder) else []


def main():
    root = os.path.abspath(sys.argv[1] if len(sys.argv) > 1 else os.path.join("..", ".."))
    own = os.path.join(root, "Modules", "CoopCampaignX", "languages", "tr")
    sources = [os.path.join(root, "Modules", "Native", "languages", "tr"), os.path.join(root, "languages", "tr")]
    if not os.path.isdir(os.path.join(root, "Modules", "CoopCampaignX")):
        print("Ana Warband klasorunu arguman olarak verin.")
        return 1
    total = 0
    for name in sorted(set(sum([names(d) for d in [own] + sources], []))):
        path = os.path.join(own, name)
        old = read(path)
        if old is None and os.path.isfile(path):
            continue
        new = clean(old or "")
        have = set(line.split("|", 1)[0] for line in new.split("\n") if "|" in line)
        for folder in sources:
            for line in (read(os.path.join(folder, name)) or "").splitlines():
                key = line.split("|", 1)[0]
                if "|" not in line or key in have or clean(line) == line:
                    continue
                have.add(key)
                new += ("" if not new or new.endswith("\n") else "\r\n") + clean(line) + "\r\n"
                total += 1
        if new != (old or ""):
            if not os.path.isdir(own):
                os.makedirs(own)
            with open(path, "wb") as f:
                f.write(new.encode("utf-8"))
            print("  [OK] " + path)
    print("Tamamlandi. Eklenen duzeltilmis satir: %d" % total)
    return 0


if __name__ == "__main__":
    sys.exit(main())

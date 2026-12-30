# Warband Together: No Limit (X1)

X1 uses the v66 packet layout. The HELLO module ID and the save header version are both 6601. The wire protocol stays at 66. Steam discovery requires WARBAND_COOP_X1 and version x1. LAN discovery uses X1-specific request and reply markers. The launcher requires manifest channel experimental. Stable v66 saves, manifests and sessions are incompatible.

The [remote tavern test](UZAK_HAN.md) uses isolated Steam message channels 910, 911 and 3871. It leaves the X1 game protocol unchanged.

The local launcher listens on port 7388. Campaign and scene ports remain unchanged. Older examples below describe the inherited v66 design.

# Warband Co-op Campaign — Ağ Protokolü

Bu belge, `module_coop_constants.py` içindeki bütün ağ mesaj numaralarının tek doğrulanmış kaynağıdır.
Numaralar asla başka bir iş için yeniden kullanılmaz.

## Numara Aralıkları

- `100–199`: Oyuncu → Kampanya Sunucusu (`C2S_*`)
- `200–299`: Kampanya Sunucusu → Oyuncu (`S2C_*`)
- `300–349`: Savaş Sunucusu mesajları

## Taşıyıcı

WSE2 birleşik mesajları (`multiplayer_message_init` / `multiplayer_message_put_*` / `multiplayer_send_composite_message_to_*`, alıcıda `script_wse_multiplayer_message_received` + `multiplayer_cur_message_get_*`).
Mesaj register indeksi: `coop_msg_reg = 0`.
Gerekli motor ayarı: istemci ve sunucuda `[Network] bBreakWarbandCompatibility=true`.
**Protokol v6 Hizalama Baytı (`coop_bits_wse2_pad = 8`):** WSE2 1.1.5.8'de `mbnetBuffer::putUInt16` + bit yazıcı (`0x73b00`), mesaj gönderilirken başlık (bit 4..23) doldurulduğu sırada `word0` bit 24..31'e maskesiz OR ile yığın artığı (çoğunlukla `| 0x04`) yazabiliyor. Bu yüzden her coop mesajı (`100..349`) ilk alan olarak 8 bitlik koruma baytı (`0`) yazar ve alıcı `coop_server_on_message` / `coop_client_on_message` başında bunu atlar; gerçek veri her zaman bit 32'den (`word1` bit 0) başlar.

## Protokol 26 · Savaş dönüşü

Paket 1'in 131 ve 136 değişiklikleri v25 etiketiyle dağıtılmıştı. v26 onları ve aşağıdakileri kapsar, v25 ile bağlanmaz.

| Mesaj | Koruma baytından sonraki alanlar |
|---|---|
| 222 · Savaş sonucu | Sonuç (4: 1 zafer, 2 yenilgi, 3 çekilme), ölen (16), yaralanan (16). Sonuç 1 değilse paket burada biter. Zaferde eski alanlar aynı sırayla sürer. Yalnız HELLO sonrası gider. |
| 230 · Haritaya dön | Biçim aynı. Kazanan alanı 3 ise oyuncu kendi ayrıldı. XP ve altın alanları her zaman 0, ödülü yalnız kampanya hesaplar. |

IPC komutu 14 (`WITHDRAW`, iki yönlü; a = savaş kimliği, b = partinin savaş dosyasındaki sırası, c = generation). Savaş → kampanya: oyuncu ayrıldı, savaş sürüyor. Kayıplar `coop_battle_<slot>_g<generation>_w<sıra>` dosyasında. Kampanya → savaş: oyuncu haritada ama partisi hâlâ savaşta görünüyor, geri çağır. Savaş dosyasına `p<i>_wd` (1 bekliyor, 2 bildirildi), `pl_<uid>_ret`, `last_side` ve `no_contest` eklendi. Olay kaybolursa aynı satır son sonuçla (END) kapanır. Kayıt şeması 1601 kalır.

## Protokol 17 · Pazar ve timar inşaatı

| Mesaj | Koruma baytından sonraki alanlar |
|---|---|
| 128 · Teklif isteği | Merkez (16), işlem türü (4), pazar imleci ya da bina türü (8). Tür 1 alış, 2 satış, 3 inşaat, 4 son işlem durumu. |
| 250 · Teklif | Merkez (16), tür (4), stok yuvası/bina türü (8), teklif numarası (30), kayıt seri numarası (30), mal/bina (16), miktar/gün (8), dinar (24). Teklif numarası 0 ise işlem yapılamaz. |
| 129 · Teklifi kabul et | Merkez (16), teklif numarası (30), kayıt seri numarası (30). |
| 251 · İşlem sonucu | Merkez (16), durum (4). 0 kabul edilmedi, 1 kaydedildi, 2 kayıt onayı bekliyor, 3 işlem geçmişi boş, 4 ortak kayıt aralığı henüz dolmadı. |

Sunucu fiyatı, stoğu, kasaları ve timar sahipliğini kabul sırasında yeniden doğrular. Teklif bağlantıya bağlıdır ve 15 saniye geçerlidir. Yuva 485 son uygulanan seri numarasını kampanya kaydında tutar. Yuva 486 son doğrulanmış seriyi tutar. Kayıt doğrulanamazsa durum sorgusu aynı mutasyonu tekrar uygulamadan kayıt onayını dener. 205 ve merkez güncellemesi paketi inşaat durumunu, bitiş saatini ve bina bayraklarını da taşır. Eski 121 çağrısı emekliye ayrıldı. Kampanya kayıt şeması 1601.

## Protokol 18 · İşletmeler ve ekipman tüccarları

- Tür 1 ve 2 için 128 ve 250 paketlerinin sonuna tüccar türü (4 bit) eklenir. 0 mal, 1 silah, 2 zırh, 3 at. Tüccar kimliğini yerleşim ve türden sunucu seçer.
- 128 tür 5 için imleç, 0 ile işletme durumunu ya da 1–9 ile Native üretim seçeneğini ister. Tür 6, imleç 0 ile satış teklifi ister. 250’nin mal alanı ürünü, miktar alanı inşaat gününü ve dinar alanı işlem bedelini taşır. Ek alanlar durum (4 bit) ve tahmini haftalık sonuç (24 bit, +2^23). Durum 0 boş, 1 açılış teklifi, 2 inşaat, 3 faal, 4 eski işletme, 5 kullanılamıyor, 6 satış teklifi. Kabul yine 129 ile yapılır.
- 226’nın işletme sonucu ve net toplam alanlarında 24 bit işaretli değer +2^23 ile taşınır. 124 ham satın alma çağrısı etkisizdir.

## Protokol 19 · Kamp takası

- 130 istek türü 4 bit. 0 yakın oyuncu sorgusu, 1 teklif, 2 kabul, 3 iptal, 4 son kayıt durumunu sorgular. Teklifin alanları hedef parti (16), yuva (8), eşya (16), miktar (8), dinar (24, +100000). Yuva 255 yalnız altın hediyesinde kullanılır. Kabul 30 bit teklif numarası taşır.
- 252 cevap alanları tür (4), parti (16), teklif (30), eşya (16), miktar (8), dinar (24, +100000). Tür 0 yakın oyuncu, 1 gelen teklif, 5 teklif temizlendi. Sunucu iki bağlı sahipliği, harita mesafesini, stoğu, bakiyeleri ve 30 saniye geçerliliği kabul sırasında tekrar doğrular. Sonuçlar 251 ile bildirilir.
- İki oyuncunun işlem serileri aynı kampanya dosyasına yazılır. Onaylanamayan kayıtta son işlem sorgusu yazımı tekrar doğrular. Sunucu günlüğü oyuncu adı ve adresi yerine teklif numarası, parti kimlikleri ve sonuç kodu kullanır.

## Protokol 20 · Karakter, ekipman ve savaş ödülü

- 131 karakter eylemi. Tür (4), seçim (8), görülen seviye/değer (10). Tür 0 nitelik, 1 beceri, 2 silah ustalığı, 3 güncel karakter durumu. Tür 4 toplu harcama (Paket 1): seçim satır sayısıdır, ardından satır × [tür (4), seçim (8), eski (10), yeni (10)]. Her adım ayrı doğrulanır, bütün paket tek 221 ile yanıtlanır. 221 yanıtının sonunda kalan üç puan bakiyesi 16’şar bit taşınır. Eski 115 stat anlık görüntüsü yetkili durumu değiştirmez.
- 132 ekipman eylemi. Kaynak ve hedef yuvalar 8’er bit, ardından eşya, nitelik değiştiricisi ve miktar. Hedef 255 ilk boş sırt çantası yuvası. 213 sunucu envanterini geri yollar.
- 116 terfi isteğinin sonuna beklenen kaynak yığın büyüklüğü (10 bit) eklendi. Yeniden oynatılan eski istek yeni yığını terfi ettiremez.
- 222 savaş özeti sonuna savaş ID ve generation 30’ar bit eklenir. 133 ödül isteği tür (4), savaş ID (30) ve generation (30) taşır. Tür 0 esir/kurtarılan asker, 1 ganimet. 117 ve 118 istemci anlık görüntüleri kampanya envanterini değiştirmez.

## Protokol 24 · Pazar envanteri ve sepet

| Mesaj | Koruma baytından sonraki alanlar |
|---|---|
| 135 · Pazar sayfası isteği | Merkez (16), dükkân (4), sıfır tabanlı sayfa (4). |
| 253 · Pazar sayfası | Merkez (16), dükkân (4), sayfa (4), teklif (30). Teklif sıfırsa paket burada biter. Ardından seri (30), kayıt bekliyor (1), oyuncu ve tüccar altını (24 + 24), önce tüccar sonra oyuncu için sekizer yuva × [eşya (16), değiştirici (8), miktar (8), fiyat (24)]. Eşya 0 boş yuvayı, fiyat 0 takasa kapalı eşyayı gösterir. |
| 136 · Sepeti onayla | Merkez (16), dükkân (4), teklif (30), seri (30), satır sayısı (4), en çok altı satır × [yön (2), kaynak yuva (8), eşya (16), değiştirici (8), miktar (8), fiyat (24)]. |
| 254 · Sepet alındısı | Merkez (16), teklif (30), seri (30), sonuç (4). Sonuç kodları 251 ile aynıdır. |
| 136 · Native pencere (satır sayısı 0) | Aynı başlık, ardından başlangıç (8), adet (8). Adet 1-64 ise satır × [yön (2), yuva (8), eşya (16), değiştirici (8), miktar (8), taşınan (8)]. Adet 255 son parçadır (Paket 1): net altın (25, +15999999), yerleşim satırı (8), satır × [yuva (8), eşya (16), değiştirici (8), miktar (8)]. Yerleşim alışverişle aynı kayda yazılır. Adet 0 eski son parçadır, yerleşim taşımaz. |

Sunucu taraflara ait paket yuvalarını 10’dan başlayarak sayfalar. Sepet farklı sayfalardan satır içerebilir. Bir kaynak yuvası tek satırda kullanılabilir. Fiyat, mevcut yığının tamamı için hesaplanır. UID, ziyaret, teklif süresi, stok, fiyat ve her iki kasanın bakiyesi yeniden doğrulanır. Başarılı sepet tek bir kampanya kayıt serisi tüketir. İstemci 254 alındısını bekleyen teklif ve seriyle eşleştirir. Protokol 24 istemcisi v23 lobisine veya kampanyasına katılmaz. Kayıt şeması 1601 kalır.

## Protokol 23 · Kampanya girişi

- Yalnız v23 Steam odası ve 23 numaralı kampanya protokolü kabul edilir. 200 WELCOME ve 100 HELLO alan genişlikleri korunur. Sunucu geçerli UID için aynı WELCOME paketini dört saniyede bir, HELLO onayına veya 120 saniyelik giriş sınırına (`coop_entry_timeout_ms`) kadar tekrar gönderebilir. Fazladan gelen HELLO sessizce atlanır.
- Tünel kontrol kanalı (kanal 1): host, `OK` ve her `PONG` ardından `WORLD:<n>` gönderir. `n` yalnızca artar; tek sayı dünya açık, çift sayı kampanya sunucusu yeniden açılıyor demektir. Konuk oyununu buna göre kapatır ve açar. Bilinmeyen mesajlar yok sayıldığı için sürüm numarası değişmedi.
- 201 reddetme nedeni 5 kampanya giriş zaman aşımıdır. HELLO, parti bağlantısı sağlanmış ve katılma aşamasındaki oyuncu için bir kez işlenir. WSE2 bağlantısı aktif kalıp ilk oyuncu olayı kaçırılırsa HTTP döngüsü mevcut UID/sahiplik denetimleriyle bağlantıyı tamamlar.
- Steam oda bilgisi, yeni açılışın oyun başlangıcı veya kayıt yüklemesi ve ardından IPC destekli kampanya READY sinyali doğrulandıktan sonra sunulur. Sahne ve kayıt mesajları değişmedi.

## Protokol 22 · Kuşatma ve tanılama

- 113 merkez ID’sini (16 bit) taşımaya devam eder. Kuşatma isteği mevcut düşmanlığı, hazırlık ve assault yolu da hedefi ve kampanya durumunu sunucuda yeniden denetler. Paket dizilimi v21 ile aynı. Steam lobi ve HELLO sürüm kapısı v22’yi bekler.
- Başlatıcının yerel olay raporuna SDR kimlik doğrulama ve tünel kurulumu süreleri eklendi. Steam kimliği, adres ve bağlantı sırrı rapora yazılmaz.

## Protokol 21 · Parti, garnizon ve kamp

- 134 garnizon aktarımı. Merkez (16), asker türü (16), yön (4, 0 partiden garnizona, 1 garnizondan partiye), miktar (10), istemcinin gördüğü kaynak yığın boyutu (10). Sunucu sahipliği, ziyareti, mesafeyi, kapasiteyi ve güncel sayıyı denetler. 119 listeyi açar. 224 merkez (16), yığın sayısı (6) ve her yığın için asker (16), toplam (10), yaralı (10) ve terfiye hazır (10) değerlerini taşır.
- 204 altın (24), parti yığın sayısı (6), her yığın için asker (16), toplam (10), yaralı (10), terfiye hazır (10), ardından esir yığın sayısı (6), her esir yığını için asker (16) ve toplam (10), son olarak moral (7) ve oyuncu can yüzdesini (7) taşır.
- 111 tür 3 esir bırakma isteği. Eylem (4), asker (16), beklenen esir yığın boyutu (10). Uyuşursa yalnız oyuncunun kendi yığınından bir normal esir bırakılır. 126 tür (4) ve merkez (16) ile yetkili ziyarette dinlenmeyi başlatır veya durdurur.
- Kampanya kayıt sürümü 1601. Yığın XP’si her Co-op otomatik kaydına ve işlem kaydına aynı Warband dosyasında eklenir. Açılışta asker türü, sıra ve boyut eşleşirse geri yazılır. Önceki sürümün kaydetmediği XP bu alanlardan geri getirilemez. v20 ve v21 aynı Steam lobisine bağlanamaz.

## Alan Bit Genişlikleri (`module_coop_constants.py`)

| Sabit | Bit | Kullanım |
|-------|-----|----------|
| `coop_bits_wse2_pad` | 8 | WSE2 1.1.5.8 `putUInt16` `word0` bozulma koruma baytı (her mesajın başında) |
| `coop_bits_version` | 16 | `mod_version`, `protocol_version` |
| `coop_bits_party_id` | 16 | Atanan oyuncu parti numarası |
| `coop_bits_kick_reason` | 8 | `S2C_KICK` sebep kodu |

## Mesaj Tablosu

### Uygulanan Mesajlar (Adım 1)

| No | Sabit (`module_coop_constants.py`) | Yön | Ad | Alanlar (sıralı, bit genişliğiyle) | Sunucu / İstemci Davranışı |
|----|------------------------------------|-----|----|------------------------------------|----------------------------|
| 100 | `coop_ev_c2s_hello` | Oyuncu → Sunucu | `C2S_HELLO` | `mod_version` (16 bit), `protocol_version` (16 bit), `host_key` (24 bit, v54c) | Sunucu sürümü doğrular; uyuşmazsa `201` (`coop_kick_version_mismatch`) ile çıkarır, uyuşursa `slot_player_coop_state = 2` yapar |
| 200 | `coop_ev_s2c_welcome` | Sunucu → Oyuncu | `S2C_WELCOME` | `mod_version` (16 bit), `protocol_version` (16 bit), `party_no` (16 bit) | Katılan oyuncuya gönderilir; istemci `party_no`'yu kaydedip kamerayı odaklar ve `100` (`C2S_HELLO`) ile yanıtlar |
| 201 | `coop_ev_s2c_kick` | Sunucu → Oyuncu | `S2C_KICK` | `reason_code` (8 bit: `1`=dolu, `2`=sürüm uyumsuz, `3`=geçersiz) | Sunucu `kick_player` öncesi gönderir; istemci Türkçe sebep mesajı gösterir |

### Adım 2 — Native Merkez Menüsü Senkronu (protokol v3)

Native menüler değiştirilmez. Oyuncu menüyü kendi oyununda Native gibi kullanır; sunucu menü bitince farkı doğrular.

| No | Sabit | Yön | Alanlar | Davranış |
|----|-------|-----|---------|----------|
| 102 | `coop_ev_c2s_center_leave` | Oyuncu → Sunucu | `center` (16), `gold_before` (24), `gold_after` (24), `n` (6), n × [`troop` (16), `before` (10), `after` (10)] | Sunucu `slot_player_coop_center` ile eşleşmesini doğrular; artış sadece köyün gönüllü askeri için kabul (Native kural: 10 dinar/kişi, sonra gönüllü = -1), azalma = asker bırakma. Altını sunucu kendisi hesaplar. Sonunda `204` gönderir. |
| 204 | `coop_ev_s2c_party_sync` | Sunucu → Oyuncu | `gold` (24), `n` (6), n × [`troop` (16), `size` (10), `wounded` (10)] | Oyuncunun kendi partisi + altını (gerçek durum). |
| 205 | `coop_ev_s2c_center_enter` | Sunucu → Oyuncu | `center` (16), `ptype` (4), `faction` (16), `rel` (24, +2^22), `coop_center_sync_slots` sırasıyla her slot (24, +2^22) | İstemci merkez kopyasına yazar, partisini/altınını `p_main_party`/`trp_player`'a yansıtır, anlık görüntü alır, `jump_to_menu` ile Native menüyü açar. |
| 206 | `coop_ev_s2c_center_poll` | Sunucu → Oyuncu | (boş) | Menüsü açık oyunculara ~2 sn'de bir. İstemci haritaya dönmüşse (`map_free`) `102` gönderir. |

### Anında işlemler (protokol v4)

| No | Sabit | Yön | Alanlar | Davranış |
|----|-------|-----|---------|----------|
| 104 | `coop_ev_c2s_recruit` | Oyuncu → Sunucu | `center` (16), `troop` (16), `amount` (10) | Native `script_village_recruit_volunteers_recruit` sonundaki tek satırlık kancadan, toplandığı an. Sunucu Native kurallarıyla uygular; ilk gelen alır (gönüllü = -1). Eksik verirse `212` + `204`. |
| 211 | `coop_ev_s2c_center_update` | Sunucu → Oyuncu | `center` (16), slotlar (205 ile aynı sıra) | Merkez değişti; menüsü bu merkezde açık herkese. Menü açmaz. |
| 212 | `coop_ev_s2c_notice` | Sunucu → Oyuncu | metin | Ekranda bildirim. |

`204` artık değişim algılamalı: sunucu 250 ms'de bir parti+altın özetini karşılaştırır, değişmişse hemen gönderir (15 sn'lik periyodik gönderim yedek olarak durur). Menü açıkken gelen `204`, `p_main_party`/`trp_player` kopyasını da tazeler.

### Ticaret ve şehir (protokol v5)

| No | Sabit | Yön | Alanlar | Davranış |
|----|-------|-----|---------|----------|
| 103 | `coop_ev_c2s_trade` | Oyuncu → Sunucu | `center` (16), `merchant` (16), `gold` (24), `n` (8), n × [`slot` (8), `item` (16), `mod` (8), `amount` (8)] | Yalnız istenen yerleşim. Altın ve miktar dikkate alınmaz. Sunucu her satırı kendi envanterindeki eşyayla eşleştirir, uymayan satırı atlar, kalan eşyayı yerinde veya ilk boş çanta yuvasında tutar (`coop_layout_apply`). `merchant` 0 ise değişiklik kaydedilir, atlanan satır bildirilir. `merchant` merkezin tüccarıysa ardından 136 gelecektir: kayıt ve bildirim sepete bırakılır. Yanıt her zaman `213`. |
| 213 | `coop_ev_s2c_inventory` | Sunucu → Oyuncu | `troop` (16), `gold` (24), `n` (8), n × [`slot`, `item`, `mod`, `amount`] | Bir askerin envanteri. `troop` oyuncunun kendi coop askeri ise istemci `trp_player`'a yazar. Merkeze girişte oyuncunun kendisi + merkez tüccarları (muhtar / silahçı / zırhçı / atçı / tüccar) gönderilir. |

Şehir: `spt_town` karşılaşmasında da `205` gider ve `mnu_town` açılır. Native menülerdeki `(store_encountered_party, X)` derlemede `script_coop_store_encountered_party`'ye çevrilir (kampanya istemcisinde `$g_encountered_party`, tek oyunculuda aynı işlem).

### Adım 4 — Beraber Savaşma, Ortak 3B İç Mekanlar ve Birlik Emirleri (protokol v9)

| No | Sabit | Yön | Alanlar | Davranış |
|----|-------|-----|---------|----------|
| 105 | `coop_ev_c2s_attack` | Oyuncu → Kampanya Sunucusu | `target_party` (16) | Oyuncu hedef düşman partisine saldırı isteği yollar; sunucu mesafe/ilişki kontrolüyle savaş başlatır. |
| 108 | `coop_ev_c2s_join_battle` | Oyuncu → Kampanya Sunucusu | `battle_id` (16), `side` (4) | Yakındaki oyuncu açık savaşa (`coop_battle_join_window_sec` içinde) destek kuvveti olarak katılır. |
| 109 | `coop_ev_c2s_enter_scene` | Oyuncu → Kampanya Sunucusu | `center` (16), `scene_kind` (4: `0=köy`, `1=şehir`, `2=han`, `3=kale`, `4=arena`) | Köy meydanı, şehir meydanı, han, kale salonu ve arenayı ortak 3B sahne sunucusunda açar (aynı yerdeki arkadaşlar aynı sahneye iner). |
| 207 | `coop_ev_s2c_battle_available` | Kampanya Sunucusu → Oyuncu | `battle_id` (16), `slot` (4), `port` (16), `side` (4), `mode` (4: `0=savaş`, `1=ortak sahne`) | İstemci `multiplayer_connect_to_server("127.0.0.1:<port>", "", 0)` ile savaş/sahne sunucusuna bağlanır. |
| 210 | `coop_ev_s2c_battle_joinable` | Kampanya Sunucusu → Oyuncu | `battle_id` (16), `port` (16), `side` (4), `enemy_name` (string) | Yakındaki diğer oyunculara açık savaş bildirimi gider; `prsnt_coop_battle_join` ekranıyla tek tıkla savaşa katılınabilir. |
| 214 | `coop_ev_s2c_center_prices` | Kampanya Sunucusu → Oyuncu | `center` (16), `count` (8), `count × price_factor` (12) | Merkezin gerçek erzak/ticaret fiyat çarpanlarını istemciye yazar (`slot_town_trade_good_prices_begin..`). |
| 230 | `coop_ev_btl_s2c_return` | Savaş Sunucusu → Oyuncu | `winner_side` (4), `kills` (16), `xp_gain` (24), `gold_gain` (24) | Savaş bitince özet gösterilir (8-bit güvenli `event_no < 256`); istemci `multiplayer_connect_to_server("127.0.0.1:7240", "", 1)` ile kampanya haritasına döner. |
| 231 | `coop_ev_btl_s2c_hud` | Savaş Sunucusu → Oyuncu | `ally_alive` (16), `ally_res` (16), `enemy_alive` (16), `enemy_res` (16) | Savaşta kalan canlı ve yedek dalga sayıları. |
| 232 | `coop_ev_btl_c2s_retreat` | Oyuncu → Savaş Sunucusu | (sadece koruma baytı) | Oyuncu `Tab` ile savaştan çekilme / biten savaştan ayrılma isteği yollar. Savaş sürüyorsa birliği de çıkar, 230 kampanyaya bildirildikten sonra gelir (v26). |
| 233 | `coop_ev_btl_c2s_order` | Oyuncu → Savaş Sunucusu | (v26: yalnız `native_orders=0` iken gönderilir) `order` (4: `0=Hücum`, `1=Burada Dur`, `2=Beni Takip Et`) | Oyuncu kendi partisindeki birliklere `F1/F2/F3` emri gönderir. |

#### Sunucular Arası WSE2 `lsqlite3` WAL IPC (`%storage%/coop_battle_ipc.db` → `WSE\CoopCampaignX\coop_battle_ipc.db`)
> Not: WSE2 1.1.5.8'de `LuaSocket` normal mod Lua ortamına kapalıdır (yalnızca dahili `mobDebug` hata ayıklayıcısına açıktır); resmi ve sanal alandan onaylı `lsqlite3` WAL (eşzamanlı okuma/yazma, `busy_timeout=50ms`) kullanılır.
- `slots(slot, busy, battle_id, heartbeat)`: Savaş sunucuları saniyede bir `heartbeat` yazar (`os.time()`). 10 sn kalp atışı gelmeyen meşgul slot `CRASH` sayılır ve kampanya partileri kayıpsız serbest bırakılır.
- `START` (`cmd=1`, Kampanya → `battle_<slot>`): `coop_battle_<slot>` WSE2 sözlük dosyasını (INI) yükle ve savaşı başlat.
- `REINFORCE` (`cmd=2`, Kampanya → `battle_<slot>`): Güncellenmiş `coop_battle_<slot>` dosyasından yeni destek partisini sahaya çıkar.
- `END` (`cmd=3`, Savaş → `campaign`): Savaş bitti, sonuçları `coop_battle_<slot>_res` dosyasından oku ve kampanyaya uygula.

### Karakter oluşturma ve hızlı savaş girişi (protokol v11)

| No | Sabit | Yön | Alanlar | Davranış |
|----|-------|-----|---------|----------|
| 106 | `coop_ev_c2s_char_create` | Oyuncu → Sunucu | `gender` (8), `background_type` (8), `answer_2` (8), `answer_3` (8), `answer_4` (8), `start_town` (16), `name` (str), `face_keys` (str) | Native karakter menüleri istemcide oynanır; sunucu seçimleri doğrular ve Native `mnu_choose_skill` "Maceraya başla" etkilerini (derleme anında kopyalanır) oyuncunun coop askerine aynen uygular, adı/yüzü yazar, partiyi seçilen krallık şehrinin önüne taşır, `slot_party_coop_char_created = 1`. Giriş görevi (`start_phase_2_5`) yoktur. |
| 208 | `coop_ev_s2c_need_char` | Sunucu → Oyuncu | (koruma baytı) | HELLO sonrası partinin karakteri yoksa gider; istemci `mnu_start_game_1`'i açar. |

Savaşa giriş: `207` artık savaş/sahne sunucusu hedef haritayı yükleyip IPC `READY` (`cmd=5`) gönderince gider (en fazla `coop_battle_ready_timeout_ms` = 12 sn beklenir). Meydan savaşları `coop_battle_field_scene` (multi_scene_7) haritasında; savaş sunucuları boşta bu haritada beklediği için harita yüklemesi olmaz. Savaş paketi oyuncunun adını, cinsiyetini, özelliklerini, savaş becerilerini (`coop_btl_skills`) ve silah ustalıklarını taşır; savaş sunucusu oyuncuyu doğurmadan önce bunları uygular.

### Ortak 3B sahnede NPC işlemleri (protokol v13)

Köy meydanı, şehir meydanı, han, kale salonu ve arena ortak 3B sahne sunucusunda açılır (arkadaşlarla buluşma). Çok oyunculu sahnede Native diyaloğu olmadığı için NPC işlemleri panelle yapılır: oyuncu NPC'nin yanında **F** (`gk_action`).

| No | Sabit | Yön | Alanlar | Davranış |
|----|-------|-----|---------|----------|
| 234 | `coop_ev_btl_c2s_npc_use` | Oyuncu → Sahne | `agent` (16) | Sahne sunucusu ajanın 4 m içinde olduğunu doğrular, rolünü sahne sözlüğünden bulur (paralı asker, fidye tüccarı, yoldaş, köy muhtarı, lord). |
| 235 | `coop_ev_btl_s2c_npc_panel` | Sahne → Oyuncu | `role` (4), `troop` (16), `troop2` (16), `count` (16), `cost` (24) | `prsnt_coop_npc_panel` açılır. |
| 236 | `coop_ev_btl_c2s_npc_action` | Oyuncu → Sahne | `action` (4: 1=paralı asker, 2=esir sat, 3=yoldaş, 4=gönüllü), `arg` (16) | Sahne sunucusu IPC `SOCIAL` (cmd 6: a=uid, b=action·65536+arg, c=merkez) ile kampanyaya iletir. |
| 237 | `coop_ev_btl_s2c_notice` | Sahne → Oyuncu | metin | Sonuç bildirimi. |

Kampanya `script_coop_server_social`: uid'den partiyi bulur, partinin merkezin dibinde olduğunu doğrular, `script_coop_server_center_do` ile Native kurallarını uygular (`game_get_join_cost`, fidye (seviye+10)²/6, gönüllü 10 dinar, yoldaş `slot_troop_payment_request` + tek sahip), IPC `SOCIAL_RES` (cmd 7: a=uid, b=action·10+başarı, c=değer) ile döner. Sahne sunucusu sözlüğü günceller (kalan paralı asker/gönüllü, alınan yoldaş) ve oyuncuya `237` yollar. Haritaya dönüşte `204`/`213` gerçek durumu getirir.

IPC `pop_event` artık `slot`'u 5. değer olarak döndürür (`lua_to_int` 5).

> Not: Aşağıdaki "Planlanan" tablosundaki numaralar eskidir; uygulanan numaralar yukarıdaki tablolardır.

101 / 202 / 203 eski özel panele aittir; artık kullanılmaz ve başka işe verilmez.

### Native diyalog köprüsü (protokol v14)

Ortak 3B sahnede bir NPC'ye F basınca artık Native `module_dialogs.py` konuşması açılır. Konuşma **kampanya sunucusunda** çalışır, sahne sunucusu sadece metni taşır.

- Derleme sırasında `module_coop_dialogs.py` her diyalog satırını `script_coop_dc_N` (şart), `script_coop_dk_N` (sonuç), `str_coop_dt_N` (metin) olarak üretir. `trp_player` → konuşan oyuncunun askeri, `p_main_party` → onun partisi. Oyuncuya dokunan Native betikler `coop_dx_*` kopyalarıyla gelir; özgün betikler değişmez.
- Oyuncuya özel globaller (`$players_kingdom`, `$player_honor` …) ve konuşma değişkenleri her oyuncunun askerinde (slot 600–990) ayrı tutulur.
- Harita/sahne değiştiren satırlar (`encounter_attack`, `jump_to_scene`, `change_screen_loot` …) sunulmaz; ticaret/ekipman ekranları kısa bilgi notuna çevrilir.

| No | Yön | Ad | İçerik |
|----|-----|----|--------|
| 239 | Sahne → Oyuncu | `S2C_DLG_LINE` | konuşulan asker (16), seçenek sayısı (8), kapat (4), NPC metni (str, ilk parça) |
| 240 | Sahne → Oyuncu | `S2C_DLG_OPT` | no (8; 254 = NPC metninin devamı), ek (4; 1 = önceki parçaya ekle), metin (str, ≤120 bayt) |
| 241 | Oyuncu → Sahne | `C2S_DLG_PICK` | seçenek no (8; 255 = konuşmayı bitir) |
| 242 | Sahne → Oyuncu | `S2C_DLG_CLOSE` | kip (4): 1 = paket tamam, pencereyi göster; 0 = pencereyi kapat |

IPC (lsqlite3): `8 DLG` (kampanya → sahne; a=uid, b=kapat·256+n, c=asker, metin `dlgtext` tablosunda), `9 DLG_START` (sahne → kampanya; a=uid, b=asker, c=merkez·8+sahne türü), `10 DLG_CHOOSE` (a=uid, b=seçenek, −1 = kapat).

**Gerçek zamanlı tetik:** Haritada oyuncu varken sıfır aralıklı `simple_trigger` oyun döngüsünde IPC kuyruğunu işler. Kampanya saati durduğunda başlatıcının kendi kampanya sürecine bağlı gizli konsol yardımcısı her 50 ms’de bir yerel `wtick` komutunu oyun döngüsüne iletir. Aynı betik IPC, giriş zaman aşımları ve parti kilitlerini işler. WSE2 HTTP sunucu sorguları kampanyada kapalıdır. Başlatıcı, yeni dünya veya kayıt yükleme bildirimiyle birlikte oyun döngüsündeki konsol tetikleyicisinin doğrulanmasını bekler.

Hızlı işlemler (paralı asker, esir, gönüllü, yoldaş) eski 235/236 paneliyle durur: diyalog penceresindeki **Hızlı işlem** düğmesi açar. Diyalog 2,5 sn içinde gelmezse panel kendiliğinden açılır.

### Arena ve turnuva (v15, yeni mesaj numarası yok)

Ortak arena sahnesinde F → panel (rol 6 = arena; `asker2` = şehirde turnuva var mı, `adet` = arena durumu). Panel düğmeleri 236 ile `7 = antrenman`, `8 = turnuva` gönderir; bunlar **sahne sunucusunda** işlenir (IPC yok).

- **Antrenman:** Sahnedeki oyuncular mavi takım, en fazla 3'er 3'er gelen 12 kırmızı dövüşçüye karşı (künt silahlar, rastgele 5 donanım). Yere serilen oyuncu tur bitene kadar doğmaz.
- **Turnuva:** 4 tur; her tur oyuncular iki takıma dağıtılır (iki oyuncu karşı karşıya düşer), takımlar 4/3/2/1 kişiye NPC ile tamamlanır. Kaybeden takımdaki ve yere serilen oyuncu elenir. Finalde iki oyuncu kalırsa düello olur.
- **Ödül:** Sahne sunucusu IPC `6 SOCIAL` ile `5 = arena` (yere serme ×5 + galibiyet 30 dinar, aynı miktar deneyim) ve `6 = turnuva` (300 dinar, 250 deneyim, +15 ün; şehrin turnuvası biter, ilk kazanan alır) gönderir.

### Planlanan Sonraki Mesajlar (Adım 2–4)

| No | Yön | Ad | Adım | İçerik |
|----|-----|----|------|--------|
| 101 | Oyuncu → Sunucu | `C2S_CHAR_CREATE` | Adım 2 | geçmiş seçimleri, isim |
| 102 | Oyuncu → Sunucu | `C2S_ENTER_CENTER` | Adım 3 | yerleşim no |
| 103 | Oyuncu → Sunucu | `C2S_TRADE` | Adım 3 | alınan/satılan eşya farkı |
| 104 | Oyuncu → Sunucu | `C2S_RECRUIT` | Adım 3 | yerleşim no, adet |
| 105 | Oyuncu → Sunucu | `C2S_ATTACK` | Adım 4 | hedef parti no |
| 106 | Oyuncu → Sunucu | `C2S_LEAVE_CENTER` | Adım 3 | yerleşimden çıkış |
| 107 | Oyuncu → Sunucu | `C2S_PAUSE` | Adım 2 | duraklat/devam (sadece host) |
| 108 | Oyuncu → Sunucu | `C2S_JOIN_BATTLE` | Adım 4 | açık savaşa katıl |
| 202 | Sunucu → Oyuncu | `S2C_CHAR_SYNC` | Adım 2 | para, deneyim, özellikler, beceriler |
| 203 | Sunucu → Oyuncu | `S2C_OPEN_CENTER` | Adım 3 | yerleşim no, menü no |
| 204 | Sunucu → Oyuncu | `S2C_RESULT` | Adım 3 | isteğin no'su, sonuç kodu |
| 205 | Sunucu → Oyuncu | `S2C_INV_SYNC` | Adım 2–3 | envanter yuva no, eşya, niteliği |
| 206 | Sunucu → Oyuncu | `S2C_NOTICE` | Adım 2+ | metin |
| 207 | Sunucu → Oyuncu | `S2C_BATTLE_AVAILABLE` | Adım 4 | savaş no, port |
| 208 | Sunucu → Oyuncu | `S2C_NEED_CHAR` | Adım 2 | karakter dosyası yok, oluşturma ekranı |
| 209 | Sunucu → Oyuncu | `S2C_TIME_STATE` | Adım 2 | zaman akıyor/duraklatıldı |
| 210 | Sunucu → Oyuncu | `S2C_BATTLE_JOINABLE` | Adım 4 | yakında katılınabilir savaş var |


### Protokol v16–v20.1 — Harita Etkileşimi, Kamp, Turnuva, Karakter/Terfi ve Native Savaş Sonu

#### İstemci `my_troop` Kuralı ve Zaman Aşımları
- **İstemci Asker Kuralı (`my_troop`):** WSE2 çok oyunculu sefer modunda oyuncunun gerçek envanteri, nitelikleri, becerileri ve silah ustalıkları `"trp_player"` yerine kendi askerinde (`multiplayer_get_my_player` → `player_get_troop_id`, yani `trp_coop_player_NN`) tutulur. Tüm istemci okuma/yazma işlemleri (`C` ekranı, kitap okuma, savaş sonu ganimeti) `:my_troop` üzerinde çalışır (tek oyunculuda `"trp_player"` yedektir).
- **Geçiş & IPC Zaman Aşımları:** `coop_battle_ready_timeout_ms = 4500` ms (`READY` el sıkışması tamamlanmadan erken bağlanmayı önler), `lsqlite3` WAL `busy_timeout = 1000` ms, savaş sunucusu kalp atışı aralığı `3 sn`, `HEARTBEAT_TTL = 25` sn (Split-Brain koruması: yeniden başlayan slot `busy=1` görürse kampanyaya anında `CMD_CRASH` yollar).
- **Sunucu FPS Tavanı:** `server_config.ini` ve `battle_config_0..5.ini` içinde `iMaxFrameRate=60`.

| No | Sabit (`module_coop_constants.py`) | Yön | Alanlar | Davranış |
|----|------------------------------------|-----|---------|----------|
| 110 | `coop_ev_c2s_map_dlg_pick` | Oyuncu → Sunucu | `idx` (8) | Harita etkileşim diyaloğu seçimi (`0`=Saldır, `1`=Bilgi, `2`=Ortak çağrı, `3`/`255`=Ayrıl). `1`/`2`/`3` sonunda etkileşim kilidi temizlenir. |
| 111 | `coop_ev_c2s_camp_action` | Oyuncu → Sunucu | `action` (4), `arg` (16) | `1`=Esirleri orduya kat (Moral -3), `2`=Okunabilir kitap seçimi (`readable_books_begin..end`). |
| 112 | `coop_ev_c2s_raid_village` | Oyuncu → Sunucu | `center` (16) | Gerçek zamanlı köy yağması (12 saat); bitince `svs_looted` + ganimet altını + Onur -2. |
| 113 | `coop_ev_c2s_siege_center` | Oyuncu → Sunucu | `center` (16) | Mühendislik süreli kuşatma merdiveni; hazır olunca duvar sahnesinde taarruz ve zaferde fetih (`script_give_center_to_faction`). |
| 114 | `coop_ev_c2s_tourn_reg` | Oyuncu → Sunucu | `action` (4), `center` (16) | Native `slot_town_has_tournament` süresine bağlı ortak turnuva kaydı (`1`=kayıt, `2`=iptal, `3`=hazır/erken başlat). |
| 115 | `coop_ev_c2s_char_sync` | Oyuncu → Sunucu | `STR..CHA` (4×8), 14 beceri (14×4), 6 silah ustalığı (6×10) | `C` ekranı gelişimini `init_attr + lvl + 4` tavanıyla doğrular ve kaydeder. |
| 116 | `coop_ev_c2s_party_upgrade` | Oyuncu → Sunucu | `troop` (16), `branch` (4), `count` (8) | `P` ekranı asker terfisi; sunucu doğrular, ücreti düşer ve `204` ile onaylar. |
| 117 | `coop_ev_c2s_post_battle_pris` | Oyuncu → Sunucu | `n` (6), n × [`troop` (16), `count` (8)] | Native `change_screen_exchange_with_party` sonrası fark (delta) bazlı esir doğrulaması (`coop_pb_<uid>`). |
| 118 | `coop_ev_c2s_post_battle_loot` | Oyuncu → Sunucu | `n` (8), n × [`slot` (8), `item` (16), `mod` (8), `amt` (8)] | Native `change_screen_loot` sonrası yuva değişimlerini koruyarak yalnızca artış kadarını `coop_pb_<uid>` havuzundan onaylar. |
| 215 | `coop_ev_s2c_tavern_info` | Sunucu → Oyuncu | merkez, esir, paralı asker, yoldaşlar | Hızlı han menüsü bilgisi. |
| 216 | `coop_ev_s2c_map_dlg_line` | Sunucu → Oyuncu | `troop` (16), `n_opts` (8), `close` (4), `text` (str) | Harita etkileşim diyaloğu başlık ve metni (`prsnt_coop_dialog`). |
| 217 | `coop_ev_s2c_map_dlg_opt` | Sunucu → Oyuncu | `idx` (8), `text` (str) | Harita etkileşim diyaloğu seçeneği. |
| 218 | `coop_ev_s2c_map_dlg_close` | Sunucu → Oyuncu | — | Harita etkileşim diyaloğunu kapatır (saldırı önceliği / uzaklaşma / zaman aşımı). |
| 219 | `coop_ev_s2c_camp_info` | Sunucu → Oyuncu | kamp/kitap/durum bilgisi | Kamp menüsü durum bildirimi. |
| 220 | `coop_ev_s2c_battle_collide` | Sunucu → Oyuncu | `bid` (16), `slot` (4), `port` (16), `can_att` (4), `can_def` (4), `att_name` (str), `def_name` (str) | Haritada devam eden savaşa fiziksel çarpınca taraf seçim penceresini (`prsnt_coop_battle_join`) açar (3.5 sn spam korumalı). |
| 221 | `coop_ev_s2c_char_sync` | Sunucu → Oyuncu | `lvl` (8), `xp` (24), `STR..CHA` (4×8), `renown` (16), `honor+1000` (12), `rtr` (8), 14 beceri, 6 ustalık | Karakter gelişimi ve itibar senkronu (`:my_troop`). |
| 222 | `coop_ev_s2c_post_battle` | Sunucu → Oyuncu | `pct` (8), `gold` (24), `xp` (24), `renown` (16), `has_loot` (4), `pr_n` (6), `pr_n` × [`troop` (16), `count` (8)] | Katkı paylı Native savaş sonu ekranını (`mnu_coop_post_battle`) açar. |

## v25

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 244 | Sunucu → Oyuncu | `S2C_WORLD_STATE` | kendi fraksiyon(8), her fraksiyonla ilişki+100 (8), her köyün durumu(4). En sık 4 sn'de bir ve 229 ile birlikte |
| 112 | Oyuncu → Sunucu | `C2S_RAID_VILLAGE` | mode=3 eklendi: haydut basan köyü kurtar |

## v27

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 246 | Sunucu → Oyuncu | `S2C_QUEST` | tür(4). 0 = listeyi boşalt. 1 = durum: görev(8), durum(4), kalan gün(16), veren+1 (24), alındığı saat(24), başlıktaki sayı(24). 2 = metin: görev(8), alan(4: 0-2 başlık adı, 3 görev metni, 4 konum notu), metin(str). 3 = görev kalktı: görev(8) |

## v28 (Paket A: Native menü köprüsü)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 200 | Sunucu → Oyuncu | `S2C_WELCOME` | Sona eklendi: native_menus(4) |
| 247 | Sunucu → Oyuncu | `S2C_NATIVE_MENU` | tür(4). 0 = menü kapandı. 1 = başla: Native menü no(16), seri(16), seçenek sayısı(8), resim(16). 2 = metin: seçenek no(8, 255 = menü yazısı), ek(4, 1 = öncekine ekle), istemci işlemi(8), bilgi(16), metin(str). 3 = göster: seri(16) |
| 137 | Oyuncu → Sunucu | `C2S_MENU_PICK` | seri(16), seçenek(8). 253 = kamp menüsünü aç, 254 = istemci yerel menüye geçti. Serisi eski olan seçim düşer |

İstemci işlemi 0 ise seçim sunucuya gider. 1-10 (`coop_menu_do_*`) bugünkü Native pencere ve ortak sahne yoludur, istemcide çalışır.

## v29 (Paket B1)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 244 | Sunucu → Oyuncu | `S2C_WORLD_STATE` | Sona eklendi: her şehir ve kalenin kuşatma durumu(1) |
| 229 | Sunucu → Oyuncu | `S2C_WORLD_FIEFS` | Artık bütün merkezler gider, lord 0 = sahipsiz. Harita değişince herkese bir kez |
| 227 | Sunucu → Oyuncu | `S2C_KINGDOM_NAME` | 229 ile birlikte, adı konmuş her oyuncu krallığı için |

## v30 (Paket B2)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 120 | Oyuncu → Sunucu | `C2S_GARRISON_SYNC` | Biçim aynı. Artık garnizonun istenen hali: yığın sayısı en çok 63, aynı pencere açıkken birden çok kez gidebilir |
| 224 | Sunucu → Oyuncu | `S2C_GARRISON_OPEN` | Biçim aynı. Son alan (1) hep 1: Native değişim penceresi açılır |
| 207 | Sunucu → Oyuncu | `S2C_BATTLE_AVAILABLE` | Taraf alanı savaşı başlatana da gerçek tarafını taşır (sur savunmasında 1) |

## v31 (Paket B3)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 238 | Savaş sunucusu → Oyuncu | `BTL_S2C_PLAYER_LOOK` | Bayraktan sonra taraf (4, 0 bilinmiyor, 1 + taraf) eklendi |
| 243 | Savaş sunucusu → Oyuncu | `BTL_S2C_PARTY_BANNER` | Sayı (8), sonra her asker için: ajan (16), taraf + 1 (4), komutan oyuncu + 1 (8, 0 yok), bayrak (`coop_bits_troop`, 1 bayraksız) |

Sunucunun doğumdan sonra verdiği taraf ve bölük istemciye kendiliğinden gitmez, 243 bunu taşır. Yeni giren oyuncuya bütün canlı askerler, sonra yalnız değişenler gider.

Savaş dosyasına `field` (0 açık alan, köy ve sığınak için `coop_field_*`) ve `battle_size` eklendi. IPC komutları aynı. Konsol komutu `wsave` kaydı hemen alır ve `KAYIT_ODA` satırını yazar (başlatıcı oda kapanırken kullanır).

## v32 (Paket S1)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 238 | Savaş sunucusu → Oyuncu | `BTL_S2C_PLAYER_LOOK` | Yüz anahtarından sonra: karakter mi (1). 1 ise seviye (6), 4 özellik (8'er), 42 yetenek (4'er, `header_skills.py` sırası), 6 silah ustalığı (10'ar) |
| 248 | Sunucu → Oyuncu | `S2C_WOUNDED` | Birlik sayısı (8), sonra her biri: birlik (16), başka birliğe bağlı (1), yaralı yığın sayısı (4), yığın başına asker (16) ve yaralı (10). 3 sn'de bir, 15 uzaklığa kadar lord ve oyuncu birlikleri, ayrıca yaralısı olan diğerleri |

Savaş dosyasına eklendi: `p{i}_morale`, oyuncu için `h1_<uid>_*`, yoldaş ve lord için `h0_<asker>_*` (`lv`, `hp`, `at0-3`, `sk0-41`, `wp0-5`, `eq0-8`, `md0-8` eşya kalitesi). Eski `pl_<uid>_at/sk/wp` kalktı. Savaş sunucusu kendi kopyasında `p{i}_s{j}_due` (sahaya çağrılan) ve `p{i}_wait` (oyuncusunu bekleyen birlik) tutar. Sonuç dosyasında `h0_<asker>_end` (can) ve `h0_<asker>_kills`. IPC komutları aynı.

## v33 (Paket YAYIN Kısım 1)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 120 | Oyuncu → Sunucu | `C2S_GARRISON_SYNC` | Pencere kapanınca bir kez, yalnız fark: merkez (16), tür sayısı (6), tür başına asker (16), yön (1: 0 garnizona, 1 birliğe), sayı (10). Yanıt tek: 204 |
| 138 | Oyuncu → Sunucu | `C2S_WINDOW_ALIVE` | Açık pencereler (4): 1 menü, 2 konuşma, 4 savaş sonu. 206 yoklamasına yanıt, 2 sn'de bir ya da değişince |
| 206 | Sunucu → Oyuncu | `S2C_CENTER_POLL` | Alanı yok. Artık konuşma ve savaş sonu kilidinde de gider |
| 248 | Sunucu → Oyuncu | `S2C_WOUNDED` | "Bağlı" biti yerine bağlı olduğu birlik + 1 (16, 0 = tek başına) |

`coop_bits_amount` 8'den 10 bite çıktı (105 numaralı menü, terfi sayısı, savaş sonu esirleri).

## v34 (Paket YAYIN Kısım 2)

| No | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 233 | Oyuncu → Savaş sunucusu | `BTL_C2S_ORDER` | Sona eklendi: yer var mı (4). 1 ise x ve y (24'er, +1000000), emir ekranındaki haritaya tıklama |
| 245 | Savaş sunucusu → Oyuncu | `BTL_S2C_FALLEN` | Düşen, düşüren ve ölü ya da baygın kararı. Yazıyı istemci kendi renginde gösterir |
| 249 | Oyuncu → Savaş sunucusu | `BTL_C2S_ENGINE_ORDER` | Motor tuşlarıyla verilen emir ve bölük maskesi |
| 247 | Sunucu → Oyuncu | `S2C_NATIVE_MENU` | Yeni tür 4: serbest bekleme (4). 1 iken 2 sn'de bir yinelenir |
| 137 | Oyuncu → Sunucu | `C2S_MENU_PICK` | Yeni seçenek 252: beklerken haritaya tıklandı, Esc ya da boşluk. Seri aranmaz |

Savaş dosyasına eklendi: `p{i}_surgery`, sonradan gelen birlikte `p{i}_late`=1. Sonuç dosyasına `side{n}_defeated` okunur.

## v35 (Paket YAYIN Kısım 3, ilk adımlar)

- 125 C2S_PVP_ACTION: seçenek (4), hedef parti (16), sunucunun o konuşma adımı için verdiği belirteç (24). ESC = 15. Eski doğrudan PvP başlatma yolu kapalı.
- 228 S2C_PVP_MENU: hedef parti (16), belirteç (24), portre asker kimliği (16), cinsiyet (1), isim (str), yüz (str); sonra mevcut 216/217 konuşma satırı/seçenekleri.
- 252 tür 6: karşılıklı kabul edilen davetten mevcut takas menüsünü iki tarafta açar. Takasın çok kalemli arayüzü sonraki adımda.

## v36 (Paket YAYIN Kısım 3)

- 125/228 konuşma belirteci düzeni korunur. Ana konuşma seçenekleri 5 birlikte saldırı, 6 düello, 7 saldırı, 8 bahisli düello. Esir konuşması ayrı adımlarda serbest bırakma ve fidye onayı kullanır.
- B3 START dosyasında `field=3` iki oyunculu Native arena düellosudur. `p0_n` ve `p1_n` sıfırdır. Kampanya kayıt yeri `slot_battle_meta_peer_kind` 2004, bahis 2007. PvP savaşı için tür 1, düello için tür 2. Düelloda kampanya kaybı yoktur, yalnız onaylanan geçerli bahis sonuç adımında aktarılır.
- READY (207) tüm başlangıç oyuncularına kendi taraf numaralarıyla gider. Esaret oyuncunun kendi parti kaydında, saat 2005 ve günlük denetim 2006 slotlarındadır.

## v38 (Paket Savaş ve geçiş)

Eski ve yeni sürüm birbirine bağlanmaz. Mesaj numaraları ve alanları değişmedi, anlamı değişenler:

- 217 S2C_MAP_DLG_OPT: 120 baytı aşan seçenek artık parçaları birleştirilip tek mesajla gider.
- 248 S2C_WOUNDED: 2 sn'de bir. Yakındaki birlikler (0-15) ile uzaktaki lordlar (16-44) sırayla gider. "Bağlı olduğu birlik + 1" alanı esir oyuncuda esir alanı gösterir. Esir yalnız istemcide bağlanır, sunucuda kendi başına kalır.
- 247 kamp menüsü: `coop_menu_act_prisoner` = 18 ve `coop_menu_act_oath` = 19 sunucuda işlenir, istemciye yeni işlem gitmez.

IPC: komut 15 `CMD_WARM` (Kampanya → boş sahne sunucusu, a = sahne). Yüklenirken slot `idle=0` kalır, savaş verilmez. `battle_idle` yeniden kullanıma açar. En az 4 boş sunucu yoksa istek yapılmaz.

Savaş dosyasına eklendi: `friendly_fire` (0-100), `player_damage` (25-100). `p{i}_late`=1 artık başlangıçta yakında olan lordlara da yazılır, yalnız kuşatmada anlamı vardır.

`server_config.ini` [Coop]: `battle_size` (40-1000), `friendly_fire`, `player_damage`, `lord_help`. Başlatıcı bunları her dünya için oturum dosyasına yazar. `set_combat_speed` ve dost hasarı komutları `battle_N.txt` içine yazılır.

## Protokol 39 · Birlikte yol alma ve gizli sandık

Mesaj biçimleri değişmedi, anlamlar değişti. v38 ile bağlanmaz.

- 125 oyuncular arası menüde seçenek 0 artık selam değil, "Sen önden git, seninle geleyim". Sunucu konuşmayı bitirir, seçenin birliğine `ai_bhvr_escort_party` verir ve arkadaşının birliğini 2030 yuvasında (+1) tutar. Oyuncunun kendi emri, arkadaşının çıkması veya esir düşmesi takibi bitirir.
- 236 sahne işlemi 11 (7-10 arenanın): gizli sandık. Sahne sunucusu oyuncunun sandığa 250 cm'den yakın olduğunu doğrular. Kampanya, 2031 yuvasındaki bit ile her karaktere bir kez verir. SOCIAL sonucu: değer 1-3 sandık, 10 boş, 11 çantada yer yok.
- Yuva numarası 0-11 (12 sahne sunucusu, UDP 7241-7263). Kağıt üstünde çözülen savaşın yuvası 12. Kampanya sunucusu gereken sunucu sayısını `WSE/CoopCampaignX/coop_scene_pool.txt` dosyasına yazar, başlatıcı eksikleri açar.
- Oyuncuya gelen posta türü 5: köy yağmalanıyor.
- 139 C2S_CHAT (Oyuncu → Sunucu): tür (4), yazı (str). Tür 0 yazı (en çok 160 bayt), tür 1 "yanıma gel" (yazı boş). İki ileti arası en az 700 ms.
- 255 S2C_CHAT (Sunucu → Oyuncu): tür (4), gönderenin adı (str), yazı ya da gönderene en yakın yer (str). Yalnız haritadaki oyunculara gider.
- 135/136/253/254 dükkân türü 4: şehir veya kale sandığı (yalnız sahibine, fiyat 0, asker = kullanılmayan Native kâhyası). Tür 5: yoldaş, "merkez" alanı yoldaşın asker numarası.
- 140 C2S_FRIEND: tür (4), yoldaş (16). Tür 0 bilgi iste. Tür 1 yerleşim: n (8), n x [yuva, eşya, nitelik, miktar]. Tür 2 puan: tür (4), seçim (8), görülen değer (10). Tür 3 ticaret penceresi açılmadı: yoldaş yerine dükkân, sonra 7 x 16 bit durum. Sunucu günlüğe yazar ve envanteri yeniden yollar. Tür 4 yoldaş ayrılır (protokol 40).
- 255 tür 2: yoldaş (16), karakter (238 ile aynı düzen), nitelik, beceri ve ustalık puanı (16'şar), tecrübe (24).
- Sonuç dosyası: `h1_<uid>_use0..5` ve `h0_<asker>_use0..5` silah türüne göre hasar, `h{0,1}_.._kxp` öldürme tecrübesi. Yuva 2032-2038 oyuncuya söylenecek yeni ustalıklar.

## Protokol 41 (v41)

v40 ve öncesiyle bağlanmaz.

- 141 C2S_TABLE: tür (4), taraf (1), ne (2), anahtar (16), kimlik (16), azalt (1), miktar (20). Ortak masa: oyuncular arası takas, savaş alanından seçme, lorda asker verme, kendi zindanı (`module_coop_table.py`). Takasta her değişiklik iki onayı da siler. Kayıt başlamışsa masa bekler.
- 255 yeni türler: 3 konuşmanın istemcide açtığı pencere (yoldaş eşyası, karakter, asker verme), 4 masanın satırları, 5 masanın durumu.
- 137 C2S_MENU_PICK yeni seçenek 251: raporlar menüsünü sunucudan aç.
- 247 menüleri: 1000 ve üstü menü numaraları Native'de olmayan sunucu menüleridir (`coop_v41_server_menus`, sıra değişmez, yenisi sona eklenir). Metinleri `str_coop_mt_1000` ve sonrası.
- 125 oyuncular arası konuşma: satırlar artık boşluksuz sıralı gider, satırın anlamı sunucudaki 7400-7415 yuvalarındadır. Yeni seçenekler: 16 krallığını arkadaşınınkine kat, 17 arkadaşının fidyesini öde.
- 109 C2S_ENTER_SCENE: sahne türü 5 zindan. Gardiyan izin verdiyse, yer oyuncununsa ya da aynı krallıktaysa açılır. Düşman şehrine kılık değiştirerek girene yalnız 1 (sokak) ve 2 (han) açılır.
- Savaş dosyası `field`: 4 sokak ya da kale avlusu (tek başına dövüş, at ve bozgun yok).
- IPC veritabanına `chat_line` tablosu eklendi: haritadaki, savaştaki ve sahnedeki oyuncular birbirine yazabilir.
- Parti yuvaları 2060-2159 v41'indir. Bildirim kuyruğu 2060-2107.

## Protokol 42 (v42)

| Kod | Yön | Ad | Değişiklik |
| --- | --- | --- | --- |
| 224 | Sunucu → Oyuncu | `S2C_GARRISON_OPEN` | Sona eklendi: esir türü sayısı (6), tür başına asker (16), sayı (10). Oyuncu karakterleri listede yok |
| 120 | Oyuncu → Sunucu | `C2S_GARRISON_SYNC` | Sona eklendi: esir satırı sayısı (6), satır başına asker (16), yön (1: 0 zindana, 1 birliğe), sayı (10) |

- Garnizon penceresinde terfi: pencere kapanınca sırasıyla 120 (değişim), 116 (terfiler), gerekiyorsa ikinci bir 120 (terfi ettirilip garnizona konanlar) gider. Sunucu mesajları geldiği sırayla uygular.
- İstemci, pencere açıkken kendi birliğine `pf_limit_members` koyar. Motor birlik ve esir sınırını yalnız bu bayrakla uygular.

## Protokol 43 (v43)

| Kod | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 142 | Oyuncu → Sunucu | `C2S_DISCARD` | Yeni. Merkez (16), sayı (8), n x [eşya (16), nitelik (8), miktar (8)]. Envanter penceresinde atılanlar. 103'ten hemen önce gider |
| 143 | Oyuncu → Sahne | `C2S_NO_BODY` | Yeni. Alanı yok. Oyuncu sahnede ama kendi karakterini 6 saniyedir görmüyor |
| 131 tür 4 | Oyuncu → Sunucu | toplu puan | Yeni satır türü 5 (`coop_progress_left`): pencere açılırken ve kapanırken kalan ustalık puanı. Silah satırlarından önce gelir |

- 131: silah ustalığının bedeli motorun formülüyle hesaplanır (`coop_prof_worth`), pencerenin tamamı sonda bir kez ödenir. İstemcinin söylediği harcama, formülün %90'ından azsa formül geçerlidir. Her çeviklik puanı 5 ustalık puanı verir.
- Savaş dosyasına eklendi: `@kit` (1 köy eğitimi, 2 eğitim alanı, 3 hacı kılığı, 4 sopalar), `@kit_side`. Oyuncunun `eq` satırları kampanyada değiştirilmiş gelir, askerler sahnede doğarken giydirilir.
- `[Coop] loot` (100, 200, 300): savaş ganimeti, Native miktarın yüzdesi. Başlatıcı her dünya için yazar.
- Parti yuvaları 2172, 2173: menüden başlayan dövüşün kıyafeti ve kaç kişi geldiği. Savaş dosyası yazılırken okunup silinir. Oyuncu yuvaları 266, 267.

## Protokol 44 (v44)

| Kod | Yön | Ad | Alanlar |
| --- | --- | --- | --- |
| 144 | Oyuncu → Sahne | `C2S_ACT` | Yeni. Ne yapıyor (4): 0 kalk, 1 otur, 2 ye, 3 iç, 4 dans, 5 alkış, 6 selam |
| 145 | Sahne → Oyuncu | `S2C_ACT` | Yeni. Tür (4). 0: sahne türü (4), ziyafet (4). 1: ajan (16), ne yapıyor (4), animasyon (16), kanal (1), yerinde tutuluyor (1), yer geçerli (1), elindeki eşya + 1 (16), x, y, z (24 bit, +1000000), yön (10). 2: satır no (6), sayı (12), öteki kişi (16), oyuncunun adı (yazı). 3: düğün filminin çekimi (4), 0 = kendi gözü |

- Yer ve duruş 3 saniyede bir yeniden yollanır, sonradan gelen de görür.
- Satırlar (`str_coop_v44_*`) numarayla gider, herkes kendi dilinde okur.
- Sahne → kampanya (SOCIAL): 15 yemek (arg 1 yemek, 2 içki), 16 tören bitti. Kampanya → sahne: 17 kilise hazır.
- Sahne türü 6 düğün (`scn_wedding`). İstemci bunu istemez: kale salonu (3) istenir, sunucu evlenen için ya da o içerideyken kiliseyi açar.
- Sahne dosyasına eklendi: `@feast` (0 yok, 1 Native ziyafeti, 2 oyuncunun düğün ziyafeti), `@wed_npc`, `@wed_uid`, `@wed_pl_bride`, `@wed_dad`, `@wed_bishop`, `@wed_name`.
- Parti yuvaları 2174-2178. Oyuncu yuvası 268. Ajan yuvaları 70-86. Sahne eşyası yuvası 60.
- Yeni dosya: `Resource/coop_social.brf`, `tools/make_social_animations.py` ile üretilir. `module.ini` onu `load_mod_resource` ile yükler, dosya eksikse oyun açılmaz.

## Protokol 45 (v45)

| Kod | Yön | Ad | Değişiklik |
| --- | --- | --- | --- |
| 144 | Oyuncu → Sahne | `C2S_ACT` | Sona eklendi: kaç kez (4). Yeni işler: 8 kadeh, 9 bilek güreşi, 10 içki yarışı, 11 J tuşu (kaç kez basıldı, en çok 3, 200 ms'de bir sayılır) |
| 145 | Sahne → Oyuncu | `S2C_ACT` | Yeni tür 4, çubuklar: yarışma x 16 + evre (8; 0 kapat, 1 hazırlık, 2 sürüyor), benimki (11), onunki (11), kalan saniye (8), kupa doluyor (1). Yeni tür 5, iki kişilik satır: satır no (6), sayı (12), iki asker no (16, 16; oyuncu için 0), iki ad (yazı) |

- Sahne → kampanya (SOCIAL): 15 yemek artık 3 (bir kadeh) ve 4 (yarışma, beş kadeh) alır; parası yetmeyen elindekini öder. 18: yarışmayı kazandı, arg = yendiği lord (0 = oyuncu). Cevap: saygısı artan lord.
- Yemek cevabındaki "iyi geldi" biti 4'ten 8'e taşındı.
- Sahne dosyasına eklendi: `@pl_<uid>_str` (güç).
- Ajan yuvaları 87-99. Parti yuvası 2179. Oturma yuvası 3 = ayakta tutuluyor.
- Dil: başlatıcı `%APPDATA%\Mount&Blade Warband WSE2\language.txt` dosyasına dil kodunu yazar. Oyun ve sunucular açılırken okur. `languages/<kod>/z_coop.csv` dosyalarını `tools/make_languages.py` üretir, elle değiştirilmez. Çeviriler `tools/languages/texts.json` içinde.

## Protokol 46 (v46)

| No | Yön | Ad | Değişiklik |
|---|---|---|---|
| 200 | Sunucu → Oyuncu | `S2C_WELCOME` | Sona sunucunun dil kodu eklendi (yazı: tr, en, cns, ru, de, pl, fr, es) |
| 144 | Oyuncu → Sahne | `C2S_ACT` | Yeni değer 12: alkış |

## Protokol 47 (v47)

| No | Yön | Ad | Değişiklik |
|---|---|---|---|
| 111 | Oyuncu → Sunucu | `C2S_CAMP_ACTION` | Yeni eylem 8: birliğin son hâli, yalnız deneme dünyası. `arg` = satır sayısı, sonra asker (16), sayı (10) |
| 111 | Oyuncu → Sunucu | `C2S_CAMP_ACTION` | Yeni eylem 9: garnizonun sırası. `arg` = merkez, satır sayısı (6), asker (16) |
| 116 | Oyuncu → Sunucu | `C2S_PARTY_UPGRADE` | Sayı 0 = yalnız birlik listesini iste. Sayısı 1'den büyük, kabul edilen istek artık liste döndürmez |

## Protokol 48 (v48)

| No | Yön | Ad | Değişiklik |
|---|---|---|---|
| 239, 216 | Sunucu → Oyuncu | konuşma satırı | Yeni alan: ilişki çubuğu (9 bit; 0 yok, 1-201 = ilişki -100..100, 202-302 = moral 0..100) |
| 234 | Oyuncu → Sahne | `C2S_NPC_USE` | Meydan savaşında: eşya yığınını kullan, asker alanı 0 |
| 145 | Sahne → Oyuncu | `S2C_ACT` | Tür 0'ın sonuna sokak sesi eklendi (3 bit; 0 yok, 1 köy, 2 köy gece, 3 şehir, 4 şehir gece) |

- Konuşma kapanışı 2 = sahneden de çık. Sahne türü 7 = işletme. Pazar penceresi dükkânı 6 = işletmenin deposu.
- Sahne → kampanya konuşma başlatma: asker alanı = asker + (yürüyen kişinin sırası + 1) x 65536.
- Sahne dosyasına eklendi: `@night`, `@npc_<k>_w`, `@pl_<uid>_bagn`, `@pl_<uid>_bag<k>` (eşya + nitelik x 65536). Sonuç dosyasına: `@pl_<uid>_own`.
- Ajan yuvaları 101-109. Oyuncu yuvaları 218, 219, 269, 700-703. Parti yuvaları 2180, 2181. Asker yuvaları 1482, 1483, 1970-1990, 2000 ve sonrası (usta).
- LAN: UDP 7238. Soru yayınla gider, cevap yalnız Steam oda numarasını ve odanın adını taşır. Yalnız özel ağ adreslerine cevap verilir.

## Protokol 49 (v49)

- Savaş dosyasına `@soldier` eklendi (1 rastgele, 2 kapalı, 3 zayıf, 4 orta, 5 güçlü). Sonradan gelenin dosyasında `@p{n}_in` = 1 ise surların içinden gelir. `server_config.ini` [Coop] `soldier`, başlatıcıda dünya kuralı.
- Mesaj biçimi değişmedi. 234 `C2S_NPC_USE` arenada bir oyuncunun ajanını da taşıyabilir: düello konuşması. Pencere 239-241 ile gelir ve cevaplanır, seçimi sahne sunucusu işler (`coop_ad_pick`).
- Oyuncu yuvaları 7620-7624. Turnuva askerinin eski eşyası `trp_tournament_participants` 640-648, niteliği 650-658.

## Protokol 50 (v50)

- Mesaj biçimi değişmedi. 206 `S2C_CENTER_POLL` ortak masada oturan oyuncuya da gider (`slot_player_coop_table`).
- `S2C_CHAT` tür 6: kampanya saati. tür(4), saat(20), saatin yüz binde biri(17). Saniyede bir, herkese.

## Protokol 51 (v51)

- Mesaj biçimi değişmedi. İstemci terfi yolladıktan sonra 1,2 saniye 204 `S2C_PARTY_SYNC` iletilerini kullanmaz, sonra 116 `C2S_PARTY_UPGRADE` sayı 0 ile birliği yeniden ister.

## Protokol 52 (v52)

- 204 `S2C_PARTY_SYNC`: koruma baytından sonra yeni alan `ack` (10): sunucunun yanıtladığı son birlik isteğinin numarası.
- 116 `C2S_PARTY_UPGRADE`, sayı 0: `old` alanı (10) isteğin numarasıdır (1-1023). v51'in 1,2 saniyelik beklemesi kalktı.

## Protokol 53 (v53)

- 120 `C2S_GARRISON_SYNC`: merkezden sonra `serial` (10, 1-1023, daire) ve `done` (1), sonra eskisi gibi `ns`, satırlar, `np`, satırlar. İleti başına en çok 63 + 63 satır, fazlası yeni iletide. `done` = 1: lordla olan pencere kapandı, masa temizlenir.
- 103 `C2S_TRADE`: `n` alanından sonra `serial` (10). 213 `S2C_INVENTORY`: `n` alanından sonra `ack` (10), sunucunun işlediği son 103 numarası. İstemci kendi envanterinde beklediği numara gelene kadar, en çok 5 saniye, ötekileri kullanmaz.
- `coop_bits_stacks` 7 bit (204, 209, 120): 64 yığın.
- Oyuncu yuvaları 791, 792. Parti yuvaları 2190, 2191. İstemci asker yuvası 6000 + tür x 3 + 1: çözücünün talebi, + 2: pencere açılırkenki hazır sayısı.

## Protokol 54 (v54)

- 213 `S2C_INVENTORY`: Envanter Yönetimi 10 (96–119. yuvalar) için 2. parça desteği. `gold = 16777215` (ekleme işaretçisi) geldiğinde istemci mevcut 0..95 yuvalarını ve altını sıfırlamadan gelen 96+ yuvalarını ekler.
- Savaş dosyasına `@combat_ai` eklendi (1 zayıf, 2 orta, 3 iyi -> `options_set_combat_ai`).
- `[Coop]` yeni INI kuralları: `bandit_scale` (50/100/150/200), `campaign_ai` (1/2/3), `combat_ai` (1/2/3), `time_speed` (50/100/150/200), `cheats` (0/1/2). Steam lobi alanına `cheats` (`0`/`1`) eklendi.
- Yerel konsol komutları: `wpause` / `wresume` (sadece Ev Sahibi; `[COOP] PAUSE_STATE: 1|0`).
- Parti yuvaları 2192, 2193 (`phantom_sig`/`cnt`), 2194, 2195 (`pause_x`/`y`). Kayıt şeması 1601 korunur.
- v54b: biçim değişmedi. Ekleme parçasının işaretçisi `coop_inv_append_gold`. Oyuncu yuvası 793: 248'in uzak lord imleci.
- v54c: 100 `C2S_HELLO` sonuna `host_key` (24): ev sahibinin oyununda başlatıcının sayısı, konukta 0. `[Coop] host_key` iki INI dosyasına da yazılır (sunucuda oturum dosyası, istemcide `client/rgl_config.ini`). Protokol 54 kaldı, v54 ve v54b ile uyum kimliği farklıdır.
- v54d: 248'deki "bağlı olduğu birlik + 1" (16) alanının üst iki biti işaret oldu: 32768 = orada esir, 16384 = oyunda değil. Uzunluk değişmedi. Ajan yuvası 111, oyuncu yuvası 794, parti yuvası 2196 (yalnız istemci).
- v55 (protokol 55): 141 ve 252/5 satırlarında ne = 3 toprak (kimlik = yer). 144'te `coop_act_chess` (13): ne (4: 0 tuş, 1 davet, 2 hamle, 3 bırak), nereden ya da bahis sırası (6), nereye (6), terfi (3). 145 tür 6: 1 bahis penceresi (ad), 2 tahta: sen (2: 0 beyaz, 1 siyah, 2 izleyen), sıra (2), durum (4), neden (4), son hamle (7+7), süre sn (8), bahis (12), 11 x 24 bit (kare başına 4), hamle sayısı (8), her biri nereden + 64 * nereye (12), iki ad. SOCIAL işlem 19: a kazananın uid'si, b işlem * 65536 + bahis, c merkez yerine kaybedenin uid'si. Oyuncu yuvaları 7640-7649.
- v56 (protokol 56): dünya siyaseti (tür 0) her iletide bir krallık taşır, sayıdan sonra kaos biti (1). Krallık adı iletisi Native ve şehir krallıkları için de gider.
- v56b (protokol 56): ileti düzeni değişmedi. 140 türü 3'te ilk sayı 2 ise istemci yalnız çantasını ister. Satranç taşları sahne eşyasıdır, iletileri motorundur. v56 ile v56b dosyaları farklı olduğu için birbirine bağlanamaz.

## Protokol 61 (v57–v61)

v57, v58, v59 ve v60 ayrı paket olarak çıkmadı, düzenleri v61 ile birlikte geldi.

| No | Yön | Ad | Alanlar |
|---|---|---|---|
| 146 | Sahne → Oyuncu | `S2C_BTL_DRESS` | ajan (16), baş, gövde, ayak, el + 1 (16'şar): bir kahramanın sahnede giydikleri. Üç kez yollanır |
| 147 | Sunucu → Oyuncu | `S2C_TRAVEL` | oyuncu birliği (5), moral (7), yük kg (14), heybedeki at (8), kahraman sayısı (5), her kahraman: asker (16), binicilik, atletizm, iz bulma (4'er), atlı mı (1) |
| 148 | Oyuncu → Sunucu | `C2S_START` | tür (4), krallık (16): kimin yerine geçilebilir? |
| 149 | Sunucu → Oyuncu | `S2C_START` | tür (4), sıra (8, 255 = bitti), kim (16), durum (4), asker (16), sayılar (8, 8, 12, 12), ad |
| 150 | Sunucu → Oyuncu | `S2C_RIDE` | 16 kez 5 bit: her oyuncu kiminle yol alıyor, 0 = kimseyle |
| 151 | Sunucu → Oyuncu | `S2C_PACE` | haritanın hızı (4): 0 durdu, 1, 2, 3 |

- 208 `S2C_NEED_CHAR`: sona seçilebilenler (4 bit, 1 arkadaş, 2 kral ve lord) ve yeniden seçme nedeni (4) eklendi.
- 106 `C2S_CHAR_CREATE`: sona tür (4: 0 maceracı, 1 arkadaşın yanı, 2 kral, 4 lord) ve kim (16) eklendi.
- 225: dükkân 7 = kervan. Merkez alanı kervanın birliğidir.
- 111 `C2S_CAMP_ACTION`, eylem 6: 994–997 = haritayı durdur, 1x, 2x, 3x.
- 201 `S2C_KICK`: neden 6 = karakteri saklanıyor, bütün yerler dolu.
- `[Coop]` yeni INI kuralları: `start_roles` (1/2), `more_players` (1/2), `map_speed` (1/2/3), `map_speed_who` (1 ev sahibi, 2 herkes).
- Yazmaç 127 yamalı programlarındır: haritanın zamanı onunla çarpılır (1, 2, 3). Hiçbir betik başka iş için kullanamaz.
- `add_xp_to_troop` ile -15081508 (`coop_xp_wipe`) yalnız yamalı kampanya sunucusunda askerin tecrübesini siler.
- Asker sırasının sonuna `trp_coop_caravan_00..15` ve `trp_coop_archive_00..48`, `trp_coop_archive_end` eklendi. Saklanan karakter arşiv askerinin 400–405 ve 420 sonrası yuvalarında durur (düzen 1, `module_coop_v60.py`).
- Parti yuvaları 2199–2205. Oyuncu yuvaları 795–798. Asker yuvaları 300–302 (yalnız kervan satıcısı). Ajan yuvaları 112–117.

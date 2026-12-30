# Warband Together Experimental X1 · 30 Aralık 2026

**Karar** — X1 ayrı bir yerel deneme sürümüdür. Eşzamanlı gerçek oyuncu sınırı 16 olarak kaldı. 32–64 bağlantılı bir Warband dünyası, Steam SDR kapasitesi ve başka oyuncunun bilgisayarında sahne barındırma henüz doğrulanmadı. [Üç tekrarın ölçümleri](X1_olcumler.json) bu rapora eşlik ediyor.

## X1’in sınırları

Kaynak [v66, 44f0d1a](https://github.com/OmerF-CS/Warband-Together/commit/44f0d1a6b8503072c7161f6657ec280c2f6f4b83). Kampanya otoritesi ve Native simülasyonu korunuyor. Deneysel modun yolu `Modules/CoopCampaignX`, başlatıcısı `CoopCampaignXLauncher.exe`, ayarları `%APPDATA%/WarbandCoopCampaignX` altında. WSE verileri mod adına göre ayrılıyor. HELLO mod kimliği ve kayıt sürümü 6601. Mesaj düzeni 66, lobi etiketi `WARBAND_COOP_X1`, tünel sürümü `x1`, manifest kanalı `experimental`. LAN keşif iletileri ayrı. Başlatıcı arayüzü 7388 kullanıyor. WSE2 dil tercihi motor genelinde ortak. Oyun portları paylaşıldığı için iki sürümü aynı anda barındırmayın.

## WSE2 kampanya sunucusu

Üç yeni dünyada sırayla 0, 16, 32 ve 64 ek parti ölçüldü. Her parti 20 asker taşıdı. Test betiği yaklaşık 200 ms'de bir konum yazdı ve sonrasında değişikliği okudu. Her 16 saniyelik bölümde ilk 2 saniye dışarıda bırakıldı. Yaklaşık 13 saniyelik ölçüm penceresinde bir kayıt istendi. Toplam 12 kayıt dosyasının başlığı ve boyutu yalnızca o test dünyasının dizininden okundu. Test betiği yalnızca ayrı derleme kopyasına eklendi.

| Ek parti | CPU, tek çekirdek yüzdesi | Çalışma kümesi MiB | En uzun betik turu ms | Doğrulanmış kayıt ms, medyan / en uzun | En uzun tur aralığı ms |
|---:|---:|---:|---:|---:|---:|
| 0 | 6,13 | 150,24 | 24 | 141 / 144 | 156 |
| 16 | 6,46 | 151,09 | 4 | 151 / 168 | 170 |
| 32 | 7,44 | 151,17 | 2 | 152 / 212 | 214 |
| 64 | 6,61 | 151,56 | 4 | 154 / 158 | 161 |

CPU ve bellek sütunları üç koşunun medyanıdır. CPU yalnızca kampanya işleminin çekirdek ve kullanıcı sürelerinden hesaplandı. Betik turu gerçek zamanlı kampanya betiği ile ölçüm betiğini kapsar. Tur aralığı, kayıt dahil ardışık tetiklemeler arasındaki süreyi gösterir. İstemcinin ekranında hissedilen gecikme ölçülmedi.

32 partide 50 ms betik turu ve 1 saniye kayıt duraklaması hedefleri bu sınırlı yükte aşılmadı. 64 partideki daha düşük CPU'dan hızlanma sonucu çıkarılamaz. Test pencereleri kısa, sıra sabit ve aynı makinede başka test ve derlemeler de çalışıyordu. Her ek parti için oyuncu oturumu, HELLO, karakter, rota hesabı, görünürlük ve paket çoğaltma maliyetleri oluşmadı. Sunucunun tüm partileri hangi istemcilere gönderdiği hâlâ açık.

## Sanal bağlantılar

Go başlatıcısındaki gerçek HostTunnel ve ClientTunnel ile yerel UDP yankı sunucusu kullanıldı. Steam taşımasını bellek içindeki test bağlantısı temsil etti. Ayarlanan gidiş dönüş 30 ms, ek kayıp ve değişken gecikme sıfırdı. Her istemci yaklaşık 10 saniyede 100 adet 24 baytlık istek gönderdi. Her cevapta istemci kimliği, sıra ve kaynak portu kontrol edildi.

| Eşzamanlı istemci | Dönen / gönderilen | p50 ms | p95 ms | p99 ms | En yüksek ms |
|---:|---:|---:|---:|---:|---:|
| 16 | 4.800 / 4.800 | 32,61 | 34,64 | 35,15 | 39,09 |
| 32 | 9.600 / 9.600 | 33,09 | 36,91 | 39,00 | 42,94 |
| 48 | 14.400 / 14.400 | 33,51 | 36,18 | 40,26 | 45,63 |
| 64 | 19.200 / 19.200 | 33,57 | 36,00 | 37,36 | 48,50 |

Yüzdelikler her koşuda ayrı hesaplandı, tabloda üç koşunun medyanı var. En yüksek değer bütün koşuları kapsıyor. 64 istemci için hedef uygulama yükü yön başına 15.360 bayt/sn idi. UDP, tünel ve Steam üst bilgileri bu hesaba dahil değil. Bu ölçümden canlı haritanın bant genişliği hesaplanamaz.

## Tekrarlama

README’deki Windows ortamını hazırlayıp depo kökünde aşağıdaki komutları ayrı ayrı çalıştırın.

```powershell
.\tools\run_all_tests.bat all --with-runtime
.\tools\run_all_tests.bat recovery
python -B tools/x1_map_probe.py --rounds 3
$env:X1_LOAD = "1"
go -C golauncher test -vet=off -count=3 -run '^TestX1VirtualPeers$' -timeout 8m -v .
Remove-Item Env:X1_LOAD
```

Ölçüm ve kurtarma modülleri dağıtım paketinin dışında tutulur. Her test kendi rastgele isimli WSE2 profili, geçici veritabanı ve yeni kayıt yuvasını kullanır. WSE2, Windows Belgeler dizininde bu isimle test kayıtları oluşturabilir.

## Sonraki karar

Önce iki ayrı Steam istemcisinde X1’e giriş, kayıt ve dönüş doğrulanmalı. Ardından 16 gerçek oyunculu bir oturumda harita trafiği ve oynanabilir gecikme ölçülmeli. Bu referans olmadan 32 oyuncu sınırına geçilmemeli. Konuk bilgisayarda tek han denemesi yapılırken dünya ve kayıt yetkisi kampanya sunucusunda kalmalı.

## Derleme ve doğrulama sonuçları

- Python 2.7 Module System derlemesi 2.804 uyarı ve sıfır hata verdi. İlk referans derlemesinin uyarı sayısı aynıydı. Depodaki 1.890 değişkenin konumları korundu. v66 kaynaklarının ürettiği dört ek değişken ve 38 ek betik kimliği sonda kaldı. 23 üretilmiş ID dosyası ve 1.894 globalin sırası, kimlik değişikliklerinden önceki derlemeyle aynıydı.
- 805 opcode testinden 797’si doğrudan geçti. Python 2.7’de Lua bağlayıcısını yükleyemeyen sekiz satranç testi, Python 3 ve Lua 5.1 ile yerel bir yardımcı üzerinden ayrıca geçti. Geçici yardımcı paket ve Git dışında kaldı. Lua/SQLite 26/26, derleme sonrası denetimler 5/5, Go vet ve Windows derlemesi başarılı.
- Birleştirilen koşularda 106 ayrı Go testi geçti. Windows ortamında kabuk veya sleep isteyen dört test ve WSE2 1.1.5.9 gerektiren bir test atlandı. WSE2 1.1.5.8’in dosya kopyaları, yazı tipleri, dil listeleri, 12 sahne yapılandırması ve geçici kurulum sınandı. Deneysel başlatıcı, test dünyasında oluşturulan 1601 biçimli kayıt kopyasını değiştirmeden reddetti.
- Gerçek WSE2 sunucusunda ilk kurtarma denemesi eski geçici istek adı nedeniyle başarısız oldu. Test X1 adını kullandığında 6601 biçiminde kayıt doğrulandı. Kampanya kapalıyken 60200 numaralı oturumun sonucu kalıcı kaldı. Yeniden yüklemede bir başarılı kayıtla generation 1 onaylandı, yuva boşaldı.
- İki eşzamanlı deneme aynı 35000 portunu seçti. Biri 9/9 READY aldı, diğeri açılışta zaman aşımına uğradı. Port kontrolü tüm yerel arayüzleri kapsayacak şekilde değiştirildi. Son paket tek başına çalıştırıldığında 7/7 READY aldı. İki başarılı koşunun 59 oyun dosyası birebir aynıydı. Son manifest test araçlarının güncel özetlerini de içeriyor.

### Son WSE2 sahne koşusu

| Sahne | Örnek | START → READY medyanı ms | Sahne işlemi CPU medyanı ms |
|---|---:|---:|---:|
| Önceden açık meydan | 3 | 1.867,8 | 78,1 |
| İlk han yüklemesi | 1 | 4.868,1 | 281,2 |
| Yeniden kullanılan han | 2 | 297,7 | 31,3 |
| Kuşatma | 1 | 3.174,6 | 328,1 |

READY, sunucunun hazır olduğunu gösterir. İstemci yükleme, karakterin doğması ve oyuncunun kontrolü aldığı ana kadarki CPU ve gecikme ölçülmedi. Tekil örnekler genellenemez. Gerçek Steam/SDR oturumu ve kurulu iki sürümle kullanıcı kabulü açık.

Yerel ZIP dosyasının SHA-256 değeri `51e1a86965bfe89249009d28662274989483047e3091dd7488e485d62182b76b`. Kaynak deposuna oyun varlıkları içeren kurulum ZIP’i, test kayıtları ve kullanıcı günlükleri eklenmedi.

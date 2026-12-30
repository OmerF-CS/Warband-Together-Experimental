# Warband Together: No Limit · X1 uzak han deneyi

Kampanya sunucusu tek bir hanı farklı bir WSE2 sunucusuna açtırdı ve READY yanıtını aldı. Aynı bilgisayarda iki ayrı işlem, iki ayrı mod dizini ve iki ayrı SQLite veritabanı kullanıldı. Bağlantı kesildiğinde kampanya sonucu kendisi iptal etti ve deneme kaydını doğruladı.

**Henüz iki bilgisayarda Steam SDR üzerinden denenmedi.** Bir oyuncunun hana girip hareket edebildiği süre ölçülmedi. Normal X1 oturumları sahneleri kurucuda çalıştırır. Başlatıcının dokuz dilde görünen adı değişti. Teknik ad `CoopCampaignX`, sürüm X1, kayıt sürümü 6601, protokol 66 ve 16 oyuncu sınırı korundu.

## Ölçümler

[Ham sonuçlar](UZAK_HAN_olcumler.json) tek bilgisayarda, Steam yerine 80 ms gidiş dönüş gecikmesi eklenen bellek içi taşıma ile elde edildi. Her satır bir yeni deneme dünyasıdır. İlk iki satır geliştirme sırasında alındı. Son satır paket doğrulamasından sonra alındı.

| Koşu | Han START → READY | Kurucuda START → READY | Kampanya onayı | Kampanya onayı ve UDP yolu hazır | Han / kampanya CPU süresi | Han belleği |
|---|---:|---:|---:|---:|---:|---:|
| Normal kapatma | 3.233,8 ms | 3.333,9 ms | 3.535,6 ms | 3.536,6 ms | 156,2 / 187,5 ms | 155,1 MiB |
| Bağlantı kesintisi | 3.635,7 ms | 3.734,5 ms | 3.869,7 ms | 3.870,3 ms | 171,9 / 171,9 ms | 160,1 MiB |
| Son paket | 3.251,4 ms | 3.370,8 ms | 3.527,9 ms | 3.528,3 ms | 187,5 / 171,9 ms | 160,3 MiB |

Kampanya sütunları kurucunun START göndermesinden itibaren geçen süreyi gösterir. Son süre hem kampanya onayını hem de yönlendirme el sıkışmasını bekler. CPU ölçümleri her bir WSE2 işleminin kendi START–READY aralığındaki çekirdek ve kullanıcı sürelerinin toplamıdır. Bellek READY anındaki çalışma kümesidir. Konukta önce boş harita ısıtıldı. Süreler sunucuyu ilk açmayı, oyuncunun yükleme ekranını ve kontrolü almasını içermez. SQLite denetimi 20 ms aralıklarla yapıldı. Test sayısı performans sınırı belirlemek için yetersiz.

## Sınanan akış

1. Yalnızca özel kampanya derlemesi otomatik START üretir. Üretim modülünde bu tetikleyici bulunmaz. Konuk sunucu `town_6_tavern` sahnesini açar. Konuğun günlük kaydı ile üretim Lua IPC olayının ikisi de kontrol edilir.
2. Her deneme tek kullanımlık kimlik, dünya, yuva 1, savaş 60200, nesil 1, sahne 103 ve tür 2 ile sınırlıdır. Konuk kendi yerel girdisini oluşturur. Kayıt, veritabanı, kullanıcı kimlikleri, envanter, ekonomi ve sonuç dosyaları taşınmaz.
3. 3871 numaralı Steam mesaj kanalında WARM → START → READY → STOP → CLOSED → ACK sırası uygulanır. UDP yönlendirmesi için 910 kontrol ve 911 veri kanalı ayrıldı. Bunlar Steam kanal numaralarıdır. Yönlendirme konukta gerçek WSE2 READY sonrasında başlar.
4. Her iki taraf da sonunda yuvayı boşaltır. Kurucu yeni bir yerel işçi kaydederek eski işçiyi geçersiz kılar. WSE2 kampanyası CRASH olayını işler. Test yalnızca üretilmiş `CoopXSmoke…` profilinin 9. kayıt yuvasını doğrular. Bekleyen sonuç olup olmadığını denetler. Kopma koşusunda READY ve yönlendirme sonrasında, STOP gönderilmeden önce taşıma kesilir.
5. UDP veri yolunu ayrı testler ölçer. Gerçek HostTunnel ve ClientTunnel, yerel UDP yankı sunucuları ve üç sanal Steam kimliği kullanılır. Kampanya ve ikinci sahne kurucuda kalır. Yanlış oyuncu, yanlış kanal, eski nesil, erken veri, lobi çıkışı, kopma, yeniden bağlantı ve kaynak sınırı sınanır. Bu testlerde oyuncu paketlerini yankı sunucuları yanıtlar. WSE2 denemesinde UDP yolu kurulur ve ardından kapatılır. Oyun istemcisi bağlanmaz.

## Doğrulama

- Kampanya testlerinde 797 kontrol geçti. Python 2.7 ortamında `pathlib` bulunmadığından atlanan sekiz satranç testi, X1’deki yerel Python 3 ve Lua köprüsü üzerinden ayrıca geçti. Lua/SQLite testlerinde 26 kontrol geçti. Ayrı bir giriş denetiminde 15 geçersiz START ve READY mesajı reddedildi.
- Altı Go kontrolü beşer tekrarda geçti. Her tam tünel testinde han için 60, kampanya için 45 ve kurucudaki diğer sahne için 45 UDP isteği doğru yanıta ulaştı. Gerçek Steam aktarım kalitesi bu sayılardan çıkarılamaz.
- Ayrı paket kontrolünde beş derleme testi, Go testleri, `go vet -unsafeptr=false`, manifest ve geçici kurulum kontrolü geçti. Derleyici günlüğünde 2.804 uyarı vardı. Üretim paketindeki 59 dosyadan X1’e göre yalnızca başlatıcının içeriği değişti. Oyun uyumluluk kimliği aynı kaldı.
- Normal WSE2 sahne testinde dokuz geçişin tamamı başarılıydı. Aynı makinede başka işler de çalışıyordu. Bu ölçümler uzak han ile yerel han arasında performans karşılaştırması için kullanılmamalı.

## Tekrar çalıştırma

Windows'ta depo kökünde Go, Python 3.11, Python 2.7 ve WSE2 kurulu olmalı. `WARBAND_DIR` Warband kökünü, `PYTHON27` Python 2.7 çalıştırılabilir dosyasını gösterir. Aşağıdaki modül yolu örnektir. Yeni derlemede doğrulama aracının yazdığı klasörü kullanın.

```powershell
.\tools\run_all_tests.bat all
$env:X1_INN_MODULE = (Resolve-Path 'build\release-No-Limit-X1\module').Path
python -B tools/remote_inn.py prepare $env:X1_INN_MODULE
go -C golauncher test -count=5 -run '^TestInn(Route|LabFrame)' .
$env:X1_INN_ROLE = 'local'
go -C golauncher test -count=1 -timeout 300s -v -run '^TestInnLab$' .
$env:X1_INN_ROLE = 'drop'
go -C golauncher test -count=1 -timeout 300s -v -run '^TestInnLab$' .
Remove-Item Env:X1_INN_ROLE
```

Her çift süreç yaklaşık 2 GiB geçici çalışma kopyası bırakır. Kanıtlar `build/inn-host-*/inn.json` ve `build/inn-guest-*/inn.json` altındadır. `build/inn-fixture` özel derlemesi yalnızca testte kullanılır. Bu sürümde uyuşmayan bir hazırlık klasörü varsa araç durur. Yeni bir çalışma kopyasında yeniden hazırlayın.

## İki bilgisayarda kabul deneyi

Bu adım iki ayrı Steam hesabı ve iki ayrı Windows makinesi gerektirir. Birbirine güvenen iki kişi aynı kaynak sürümünden kendi yerel paketlerini oluşturur. Her ikisi de `X1_INN_MODULE` değerini ayarlar. Yalnızca kurucu `prepare` çalıştırır. Normal başlatıcı ve oyun kapalı kalır.

- Her iki makinede `X1_INN_PEER` karşı tarafın ondalık SteamID64 değeridir. `X1_INN_PAIR` her koşuda yenilenen, iki tarafta aynı 32 küçük onaltılık karakterdir. Örneğin kurucu `python -c "import secrets; print(secrets.token_hex(16))"` çıktısını diğer katılımcıyla özel olarak paylaşır.
- Kurucuda `X1_INN_ROLE=host`, diğer makinede `X1_INN_ROLE=guest` seçilir. Yukarıdaki `TestInnLab` komutu önce kurucuda, ardından bir dakika içinde konukta başlatılır. Deneme bitince her iki terminalde deneme değişkenleri temizlenir.
- Bu mod yalnızca belirtilen eşle Steam mesajları kullanır. Lobi oluşturmaz ve davet göndermez. Doğrudan ICE yolu kapatılamazsa durur. Her iki çıktıdaki süreler, yuva serbest bırakma, kurucudaki kayıt onayı ve konukta açılan harita ayrı ayrı kontrol edilmelidir.
- Bu aşamanın ardından gerçek bir oyuncuyla hana giriş, hareket, çıkış, tekrar giriş ve bağlantı kopması ayrıca denenmelidir. Ekonomi, eşya devri, savaş ve kalabalık oturumlar kapsam dışındadır.

# Rangkai

Aplikasi untuk merangkai klip **Hook + Body + CTA** menjadi video iklan, lengkap
dengan subtitle otomatis dari transkrip Whisper. Ada dua cara menyusunnya:

- **Kombinasi**: satu klip per bagian, misalnya 3 × 3 × 3 = 27 video. AI menilai
  apakah sambungan antar klipnya nyambung.
- **Draf**: susunan bebas dengan potongan, efek kamera, transisi, B-roll, dan teks
  layar sendiri, dibuat manual atau oleh Asisten AI. AI menilai draf secara utuh.

Keduanya bisa diputar sebelum dirender, dan kamu sendiri yang memilih video mana
yang dirender dan disimpan.

Backend ditulis dalam Go dan menjadi satu binary: API, worker, dan UI web
(di-embed). Semua pemrosesan video dikerjakan oleh FFmpeg; Go hanya mengatur
alur, antrian, dan pemanggilan AI.

## Kebutuhan

- Go 1.27+
- FFmpeg dan ffprobe (ada di `PATH`, atau atur lewat environment variable di bawah)

## Menjalankan di lokal

```powershell
go build -o bin/rangkai.exe ./cmd/server
```

```powershell
.\bin\rangkai.exe
```

Lalu buka http://127.0.0.1:8080. Data tersimpan di folder `data/`.

Alur pemakaian:

1. Buat proyek dan pilih ukuran output (misalnya 1080×1920, 30 fps).
2. Upload klip ke kolom Hook, Body, dan CTA. Setiap klip langsung dinormalisasi
   sekali di latar belakang.
3. Setelah semua klip "Siap", klik **Susun kombinasi** di panel
   **Kombinasi klasik**. Sebelum itu panel hanya menampilkan jumlah kombinasi yang
   bisa dibuat, dan AI belum menilai apa pun. Setelah disusun, bila penilaian
   AI aktif, AI menilai sambungan dan mengurutkan lanjutan satu per satu
   (kemajuannya tampil di panel), dan daftar kombinasi teratas diurutkan dari
   yang paling nyambung.
4. Klik **Pratinjau** pada kombinasi untuk menontonnya tanpa render.
   Browser memutar klip yang sudah dinormalisasi secara berurutan, jadi
   tampil tanpa menunggu file gabungan. Posisinya bisa digeser, dan titik
   sambungannya ditandai beserta nilai AI. **Putar sambungan** memutar 2 detik
   sebelum sampai 2 detik sesudah sambungan. Transkrip tampil sebagai subtitle
   pratinjau bila ada.
5. Bila susunannya perlu diubah, klik **Buat draf** pada kombinasi atau
   **Draf baru** di panel **Draf video**. Lihat [Draf video](#draf-video).
6. Centang kombinasi yang diinginkan lalu klik **Render pilihan**. Minimal satu
   kombinasi harus dipilih. Video dirender satu per satu sesuai urutan saran di
   daftar, bukan urutan kamu mencentangnya. Panel menampilkan berapa yang masih
   antre serta yang akan dirender berikutnya.

   Bila ada klip yang ditandai **Mirip H1** beserta tombol **Bukan duplikat**
   (rekaman yang sama diupload dua kali), hapus salah satunya atau klik tombol
   itu dulu.
7. Tonton hasilnya di browser. Bila penilaian AI aktif, setiap video diberi
   label **Cocok**, **Cek dulu**, atau **Tidak cocok** beserta alasannya, dan
   yang paling cocok tampil paling atas.
8. Klik **Simpan** atau **Buang** per video (atau **Simpan semua yang cocok**),
   lalu unduh satu per satu, **Unduh pilihan (ZIP)** untuk video yang disimpan,
   atau **Unduh semua (ZIP)**.

## Tes

```powershell
go test ./...
```

Tes di `internal/media` dan `internal/worker` memakai ffmpeg sungguhan. Tambahkan
`-short` untuk melewatinya.

## Konfigurasi (environment variable)

Saat start, server membaca file `.env` di folder kerja bila ada. Salin
`.env.example` menjadi `.env` lalu isi seperlunya. File `.env` tidak masuk git.
Environment variable asli (shell atau Dokploy) selalu menang atas isi `.env`.

| Variabel | Default | Keterangan |
|---|---|---|
| `RANGKAI_ADDR` | `127.0.0.1:8080` | Alamat HTTP server |
| `RANGKAI_ALLOWED_HOSTS` | kosong | Nama domain tambahan yang boleh dipakai membuka server, dipisah koma, misalnya `rangkai.contoh.com`. `.contoh.com` juga mencocokkan subdomainnya, `*` mematikan pemeriksaan. `localhost` dan alamat IP selalu boleh. Wajib diisi saat deploy di belakang domain (Dokploy) |
| `RANGKAI_DATA_DIR` | `data` | Folder upload, klip hasil proses, output, database |
| `RANGKAI_FFMPEG` | `ffmpeg` | Nama atau path ke ffmpeg |
| `RANGKAI_FFPROBE` | `ffprobe` | Nama atau path ke ffprobe |
| `RANGKAI_WORKERS` | `2` | Jumlah pekerjaan ffmpeg yang berjalan bersamaan |
| `RANGKAI_MAX_UPLOAD_MB` | `4096` | Batas ukuran satu kali upload |
| `RANGKAI_MIN_FREE_MB` | `1024` | Sisa disk minimal. Di bawah ini upload ditolak (507) dan antrian dijeda sampai ada ruang lagi. `0` mematikan pengecekan |
| `RANGKAI_AI_BASE_URL` | kosong | URL API kompatibel OpenAI, berakhiran `/v1`, misalnya 9router lokal `http://127.0.0.1:20128/v1`. Kosong = semua fitur AI mati |
| `RANGKAI_AI_API_KEY` | kosong | API key untuk URL di atas. Hanya dipakai server, tidak pernah dikirim ke browser atau ditulis ke log |
| `RANGKAI_LLM_MODEL` | kosong | Model chat untuk menilai sambungan antar klip, menilai [draf](#draf-video), membaca cuplikan gambar klip, dan menjalankan [Asisten AI](#asisten-ai), misalnya `cx/gpt-6-luna`. Tanpa `RANGKAI_STT_MODEL`, penilaian hanya memakai bukti visual |
| `RANGKAI_STT_MODEL` | kosong | Model transkrip suara (Whisper), misalnya `groq/whisper-large-v3` |

Bila `RANGKAI_AI_BASE_URL` diisi, minimal salah satu model wajib diisi. 9router
hanya mendengarkan di IPv4, jadi pakai `127.0.0.1`, bukan `localhost`.

## Keamanan

Permintaan yang mengubah data (`POST`, `PUT`, `DELETE`) dari origin lain
ditolak dengan `403` oleh proteksi lintas origin bawaan Go
(`http.CrossOriginProtection`). Origin lain termasuk port atau subdomain lain
pada situs yang sama, misalnya aplikasi lain di `http://localhost:3000` atau
di subdomain lain pada domain Dokploy yang sama. Jadi halaman web lain yang
terbuka di browser tidak bisa diam-diam memicu render, memicu panggilan AI,
mengirim pesan ke Asisten AI, menyetujui usulannya, mengubah pilihan, atau
menghapus proyek. UI Rangkai sendiri (origin yang sama) tidak terpengaruh, dan curl atau skrip yang tidak mengirim header
`Origin` maupun `Sec-Fetch-Site` tetap bisa memanggil API.

Untuk mencegah DNS rebinding (domain penyerang yang diarahkan ke
`127.0.0.1` sehingga halamannya dianggap se-origin), semua request yang
header `Host`-nya bukan `localhost`, `*.localhost`, alamat IP, atau nama di
`RANGKAI_ALLOWED_HOSTS` ditolak dengan `403`. Saat deploy dengan domain
(misalnya lewat Dokploy), isi `RANGKAI_ALLOWED_HOSTS` dengan domain itu.
Video klip untuk pratinjau (`GET .../clips/{clip}/media`) menolak permintaan
dari situs lain dengan `403`, jadi halaman lain tidak bisa memutar klipmu.

Rangkai tidak punya login. Proteksi ini tidak menggantikan pembatasan siapa
yang bisa membuka alamat server.

## Cara kerja video

**Normalisasi** (sekali per klip). Setiap klip diubah ke format yang sama persis
supaya nanti bisa disambung tanpa encode ulang:

- Video: FPS proyek, di-scale lalu di-crop ke ukuran proyek (tanpa bar hitam),
  H.264 `yuv420p`.
- Jeda senyap di awal dan akhir klip dipangkas (bisa dimatikan per proyek).
  Batasnya: paling banyak 25% durasi klip, jeda di bawah 0,3 detik dibiarkan,
  dan 0,15 detik disisakan supaya kata pertama tidak terpotong.
- Audio: AAC 48 kHz stereo. Kenyaringan diukur dulu, lalu disamakan ke
  −14 LUFS (level TikTok, Reels, Shorts) dengan satu nilai gain per klip dan
  limiter supaya tidak pecah. Ujung audio diberi fade 15 ms supaya sambungan
  tidak berbunyi "klik". Klip tanpa audio diberi audio senyap.
- Durasi dibulatkan ke kelipatan frame, lalu video dan audio dipotong ke panjang
  yang sama persis. Tanpa ini muncul celah kecil di sambungan dan hasilnya
  menjadi VFR.

Bila cara normalisasi berubah di versi baru (`media.NormVersion`), klip lama
dan output yang memakainya diproses ulang otomatis saat server start.

**Deteksi duplikat**. Ada dua lapis, keduanya hanya di dalam satu proyek:

1. *File sama persis*: hash SHA-256 dihitung saat upload. File yang sama
   persis dengan klip lain tidak disimpan dan dilaporkan sebagai "dilewati".
2. *Rekaman sama, file beda* (diekspor ulang, dikompres WhatsApp, atau awalnya
   terpotong sedikit): setelah normalisasi dibuat sidik jari berisi gambar
   kecil 16×16 abu-abu 4 kali per detik dan pola kenyaringan suara per 50 ms.
   Dua klip dianggap sama bila gambarnya hampir identik (boleh bergeser sampai
   2 detik) dan pola suaranya berkorelasi kuat. Take berbeda dengan gambar
   mirip tetapi ucapan berbeda tidak dianggap duplikat.

Klip yang lebih baru ditandai `duplicate_of` klip yang lebih lama. Render
diblokir sampai pengguna menghapus salah satunya atau menandai "Bukan duplikat".

Di luar itu, klip yang ucapannya hampir sama atau gambarnya mirip diberi
keterangan **Ucapan mirip** atau **Gambar mirip** di kartunya. Ini hanya petunjuk:
render tidak diblokir, tetapi dua draf yang hanya menukar klip mirip tidak
dianggap sebagai versi yang benar-benar berbeda.

**Cek visual**. Setelah normalisasi dibuat kartu visual 2×2 (empat cuplikan
gambar) per klip, dan diperiksa apakah awal klip gelap/hitam atau akhirnya
gambar diam. Hasilnya hanya peringatan di kartu klip; tidak memengaruhi skor
AI maupun render, dan bila gagal klip tetap siap. Klip lama dicek belakangan
oleh worker setelah semua klip dan output selesai.

**Render** (per kombinasi). Klip yang sudah dinormalisasi disambung dengan
demuxer concat FFmpeg (`-c copy`), jadi satu video selesai dalam hitungan detik.

**Pratinjau** (kombinasi dan draf, tanpa render). Browser mengambil klip
ternormalisasi langsung dari server lalu memutarnya berurutan sesuai susunan.
FFmpeg tidak dipanggil dan tidak ada file gabungan yang dibuat. Alamat video
memuat revisi klip, jadi klip yang dinormalisasi ulang tidak tertukar dengan
versi lamanya. Subtitle pratinjau ditampilkan dari transkrip yang sudah diedit.

**Render draf**. Draf dirender lewat encode ulang karena potongan, efek kamera,
transisi, B-roll, dan teks layarnya berlaku per draf. Klip asli dan draf lain
tidak berubah. Hasil ekspor memakai revisi draf yang sama dengan yang diputar.

Render kombinasi hanya mengerjakan yang dicentang. Output diantrikan sesuai
urutan saran di daftar (lewat API: sesuai urutan `combo_keys`), dan render
berikutnya masuk di belakang antrian. Output draf dan
output kombinasi lain yang sudah ada tidak disentuh. Bila kombinasi lama tidak berlaku lagi
(misalnya CTA baru ditambahkan ke proyek dua segmen), output lamanya dihapus
saat Render berikutnya, **kecuali** yang sudah ditandai **Simpan**: video itu
dipertahankan dengan tanda usang dan tetap masuk ZIP pilihan. Jumlah yang
dihapus dan dipertahankan ditampilkan setelah Render.

**Transkrip dan subtitle** (butuh `RANGKAI_STT_MODEL`). Setelah klip siap,
audionya diambil sebagai FLAC lalu dikirim ke endpoint
`/v1/audio/transcriptions` (Whisper) dan disimpan per segmen beserta waktunya.

- Segmen yang kemungkinan besar halusinasi pada bagian senyap (misalnya
  "Terima kasih" di akhir klip) dibuang memakai skor bawaan Whisper.
- Bila Whisper menebak bahasa Melayu tanpa bahasa ditentukan, transkrip
  diulang sekali dengan bahasa Indonesia.
- Klip tanpa audio dilewati. Transkrip yang gagal bisa diulang dari UI, dan
  teksnya bisa diedit (misalnya membetulkan nama produk) tanpa mengubah waktu.

Subtitle adalah pilihan saat render. Bila dicentang, setiap klip yang punya
ucapan dibuatkan salinan bersubtitle (file ASS dengan font, ukuran, dan margin
mengikuti ukuran proyek, maksimal sekitar 42 karakter per tampilan), lalu
salinan itulah yang disambung. Salinan ini disimpan dan dipakai lagi oleh semua
kombinasi selama teksnya sama. Mengedit atau mengulang transkrip otomatis
merender ulang video bersubtitle yang memakai klip tersebut; mengubah pilihan
subtitle merender ulang video yang sudah ada.

Font bawaan adalah Arial. Di Linux, fontconfig memetakannya ke font serupa,
jadi pasang misalnya `fonts-liberation` di image Docker.

## Penilaian AI dan pilihan

Butuh `RANGKAI_LLM_MODEL`. Dengan `RANGKAI_STT_MODEL`, yang dinilai adalah
transkrip ucapan setiap klip ditambah deskripsi gambarnya. Tanpa transkrip,
sambungan dinilai dari deskripsi gambar kedua klip saja dan diberi keterangan
**Visual**. Bagian ini menjelaskan penilaian kombinasi; penilaian draf ada di
[Draf video](#draf-video).

**Yang dinilai adalah sambungan, bukan video utuh.** Setiap dua klip yang
diputar berurutan (H → B, B → C) diperiksa sekali, lalu hasilnya dipakai semua
video yang memuat sambungan itu. Video tiga segmen juga diberi satu cek fakta
H … C, supaya hook dan CTA tidak saling bertentangan walau masing-masing
nyambung dengan body. Jadi proyek 5 × 5 × 5 (125 video) cukup 75 panggilan AI
untuk sambungan.

**Penilaian berjalan sebelum render, setelah disusun.** Sambungan diturunkan
dari klip yang ada, bukan dari video yang sudah dirender. AI mulai menilai
proyek setelah **Susun kombinasi** ditekan (atau Render pertama, untuk proyek
lama), lalu saran muncul tanpa perlu render. Klip yang gagal diproses atau
ditandai duplikat tidak ikut dinilai.

**Skor sambungan dihitung server, bukan AI.** Untuk setiap sambungan AI hanya
menyebut kode masalah (misalnya produk berbeda, merujuk hal yang belum
disebut, kalimat diulang) beserta kutipan persis dari transkrip. Server
membuang kutipan yang tidak ada di transkrip, lalu menghitung skor 0–100
sendiri dari bobot setiap kode. Hasilnya:

- **Cocok**: tidak ada masalah yang terbukti.
- **Cek dulu**: ada masalah ringan.
- **Tidak cocok**: ada masalah berat (produk atau fakta bertentangan) atau
  skornya di bawah 50.
- **Tidak dinilai**: klipnya gagal diproses, atau kedua klip tidak punya bukti
  yang bisa dibandingkan. Misalnya salah satunya tanpa ucapan (B-roll) atau
  transkripnya gagal, sedangkan deskripsi gambarnya juga belum ada.
- **Menunggu AI…** dan **Gagal dinilai** untuk yang belum selesai atau gagal.

Video langsung diberi label **Tidak cocok** begitu sambungan yang sudah
dinilai terbukti buruk, walau sambungan lain di video itu belum selesai
dinilai atau tidak bisa dinilai.

Alasan selalu berupa judul masalah dan kutipan, misalnya
`H1 → B2: Merujuk hal yang belum disebut: “nah yang tadi aku bilang”`.
Kutipan ucapan diambil dari transkrip asli, jadi ejaan dan tanda bacanya sama
dengan transkrip. Pengecualiannya alasan **Sambungan visual perlu dicek (deskripsi
AI)**, yang mengutip deskripsi gambar buatan AI. Rinciannya ada di
[docs/api.md](docs/api.md#penilaian-ai).

**AI juga mengurutkan lanjutan.** Untuk setiap hook, semua body dikirim
sekaligus dan AI memberi nilai **kuat**, **cukup**, atau **lemah** beserta
alasan singkat dan kutipan; begitu juga setiap body terhadap semua CTA. Itu
satu panggilan per klip asal (proyek 5 × 5 × 5: 10 panggilan tambahan).
Nilai `kuat` atau `lemah` diturunkan ke `cukup` bila kutipannya tidak terbukti ada
di transkrip, atau di deskripsi gambar untuk klip tanpa transkrip. Hasilnya menjadi **kecocokan** setiap kombinasi
(rata-rata nilai sambungannya), yang terpisah dari skor dan label di atas
dan hanya dipakai untuk mengurutkan saran. Bila AI bilang sambungan `kuat`
padahal penilaian sambungannya menemukan masalah, kombinasi itu diberi tanda
**Periksa sambungan** (berbeda dari label **Cek dulu**). Rinciannya ada di
[docs/api.md](docs/api.md#urutan-lanjutan).

**Kamu yang memutuskan.** AI tidak pernah membuang atau menahan video. Hasil
dibagi ke tab **Belum dipilih**, **Disimpan**, dan **Dibuang**; klik
**Simpan** atau **Buang** per video, atau **Simpan semua yang cocok** sekaligus.
Semuanya bisa dibatalkan per video. **Unduh pilihan (ZIP)** hanya berisi video
yang disimpan, sedangkan **Unduh semua (ZIP)** tetap berisi semua video.

Catatan perilaku:

- Penilaian berjalan di latar belakang, satu panggilan sekaligus (urutan
  lanjutan lebih dulu, lalu sambungan), dan tidak pernah menahan render.
  Hasilnya muncul sendiri di halaman proyek.
- **Lonjakan sekali setelah upgrade.** Start pertama versi ini menilai proyek
  lama yang sudah pernah dirender atau disusun (terbaru dulu). Proyek lain baru
  dinilai setelah **Susun kombinasi** ditekan. Yang dinilai adalah semua
  sambungan setiap proyek, ditambah urutan lanjutan; hasil yang sudah ada tetap
  dipakai ulang. Kosongkan `RANGKAI_LLM_MODEL` sementara
  bila belum ingin membayar biaya itu.
- Video yang salah satu klipnya gagal diproses atau ditandai duplikat kini
  tampil tanpa label AI (sebelumnya **Tidak dinilai** atau **Menunggu AI…**),
  karena kombinasinya tidak ikut dinilai. Video usang yang disimpan juga tidak
  dinilai dan tampil dengan keterangan **Tidak dinilai (kombinasi lama)**.
- Hasil yang sudah ada dipakai ulang selama isinya tidak berubah. Di proyek lain,
  hasil hanya dipakai ulang bila dinilai murni dari transkrip. Sambungan yang
  memakai analisis gambar dan urutan lanjutan dinilai lagi di sana.
  Mengedit atau mengulang transkrip membuat sambungannya dinilai ulang;
  perubahan yang hanya menyangkut huruf besar, jumlah spasi, atau tanda baca
  di antara kata tidak.
- Bila layanan AI membatasi permintaan (429), menolak API key, tidak
  mengenali modelnya, atau tidak terjangkau, penilaian dijeda sekitar
  2 menit lalu lanjut sendiri. Alasannya tampil di atas daftar hasil.
  Gangguan ini tidak membuat sambungan mana pun ditandai gagal.
- Bila satu sambungan terlalu lama dijawab (timeout, 408/504/524), atau
  mendapat error 5xx lain padahal layanan AI sedang sehat, penilaian
  juga dijeda sekitar 2 menit, lalu sambungan itu dipindah ke belakang
  antrean sehingga sambungan lain dinilai lebih dulu. Pada kali ketiga
  berturut-turut, sambungan itu ditandai **Gagal dinilai** tanpa jeda supaya
  tidak menahan sambungan lain dan tidak diulang terus.
- Bila hasil penilaian gagal disimpan ke database, penilaian juga dijeda
  sekitar 2 menit.
- Penilaian dan urutan yang gagal dicoba lagi saat **Render** diklik atau saat
  server restart.
- Menghapus proyek atau klip membuat antrean penilaian dipindai ulang, jadi
  tidak ada panggilan AI untuk sambungan yang klipnya sudah dihapus.
- Tanpa LLM, tab, Simpan/Buang, dan ZIP pilihan tetap berfungsi; hanya label
  AI yang tidak tampil.

## Draf video

Panel **Draf video** menyusun satu video dari potongan klip mana pun, misalnya
Hook, dua Body, lalu CTA. Draf hanya menyimpan susunan dan titik potong, jadi
mengubahnya tidak memproses ulang klip dan tidak memengaruhi draf lain.

- **Susun sendiri.** Klik **Draf baru**, **Buat draf** pada kombinasi, atau
  **Edit sebagai draf** di pemutar. Setiap potongan bisa digeser, dipangkas,
  diatur volumenya, dan diberi gerak kamera, transisi, B-roll senyap, atau teks
  layar. Satu draf memuat paling banyak 32 potongan.
- **Cari titik potong** menyarankan titik potong dari jeda suara, transkrip, dan
  gerakan gambar. **Putar saat ini** memutar sambungan sebelum diubah, sedangkan
  **Terapkan dan putar** menerapkan saran lalu memutar hasilnya. Perubahannya bisa
  dibatalkan dengan **Urungkan**.
- **Susun dengan AI** menyiapkan pesan untuk [Asisten AI](#asisten-ai), yang lalu
  mengusulkan satu draf atau dua sampai tiga alternatif yang benar-benar berbeda.
  **Usulkan efek AI** mengusulkan efek untuk draf yang dibuka dan menyimpannya
  sebagai salinan, jadi draf asalnya tetap utuh.
- **Putar dulu, baru ekspor.** Draf diputar langsung di browser. **Ekspor draf
  ini** merender satu draf; di panel ranking, **Render pilihan** merender draf
  yang dicentang.

**Ranking draf AI** menilai draf yang dipilih (paling banyak 16 sekaligus) setelah
**Nilai pilihan** diklik. AI membaca draf secara utuh: apa janji di pembuka,
apakah isinya menepati janji itu, dan apakah CTA-nya masih tentang hal yang sama.

- **Tujuan konten** menentukan bobot aspeknya: Balanced, Viral, Sales, UGC,
  Storytelling, atau Product Showcase. Satu penilaian menghasilkan skor untuk
  semua tujuan, jadi berganti tujuan tidak memanggil AI lagi.
- **Skor dihitung server** dari aspek yang dinilai AI, lalu diturunkan bila
  buktinya sedikit. Draf dengan produk atau fakta yang bertentangan ditandai
  **Tidak direkomendasikan**, dan skor draf yang buktinya terlalu sedikit ditandai
  **(sementara)**. Keduanya berada di urutan bawah, tetapi tetap bisa kamu render.
- **Cek gambar sambungan** sudah tercentang sejak awal dan mengirim gambar
  sambungan dari maksimal lima draf teratas. Hapus centangnya bila tidak ingin
  mengirim gambar atau menambah biaya.
- **Best Variations** mengelompokkan draf yang hanya berbeda di Hook, Body, atau
  CTA untuk uji A/B.
- Hasil terakhir disimpan. Selama draf dan klipnya tidak berubah, membuka halaman
  lagi tidak memanggil AI.

Skor menunjukkan kualitas menurut bukti yang ada, bukan ramalan jumlah penonton
atau penjualan. Rincian rutenya ada di
[docs/api.md](docs/api.md#draf-virtual-timeline).

## Asisten AI

Panel obrolan di halaman proyek. Kamu bisa bertanya, misalnya "kenapa C2
diawali hitam?" atau "kombinasi mana yang paling nyambung?". Asisten
menjawab dari data proyek (klip, transkrip, penilaian sambungan, daftar
kombinasi, video hasil), dan setiap langkahnya tampil langsung di panel.

- **Tidak ada variabel baru.** Asisten aktif bila `RANGKAI_AI_BASE_URL` dan
  `RANGKAI_LLM_MODEL` diisi (plus `RANGKAI_AI_API_KEY` bila layanannya
  butuh key). Tidak butuh `RANGKAI_STT_MODEL`, tetapi tanpa transkrip
  asisten tidak bisa membaca isi ucapan klip. Saat tidak aktif, panel
  menampilkan alasannya dan fitur lain tetap berjalan normal.
- **Aksi selalu lewat persetujuan.** Asisten hanya *mengusulkan* aksi
  (potong klip, buang awal hitam atau akhir beku, atur volume, edit atau
  ulangi transkrip, susun draf atau alternatifnya, beri efek pada salinan draf,
  susun atau render kombinasi, tandai video Simpan/Buang).
  Usulan tampil sebagai kartu dengan tombol **Jalankan** dan **Batal**, dan
  baru dijalankan setelah kamu menekan Jalankan. Menyetujui draf hanya
  menyimpannya, tidak merendernya. **Hentikan** menghentikan asisten kapan saja.
- **Draf ditinjau dulu sebelum diusulkan.** Asisten memeriksa potongan di tengah
  ucapan, alur cerita, dan gambar di sambungan. Bila ada temuan, susunannya
  diperbaiki sekali lagi sebelum kartu tampil. Temuan yang masih tersisa ditulis
  sebagai peringatan di kartu, dan tinjauan yang tidak sempat dijalankan dicatat
  di rinciannya.
- **Potongan tidak merusak file asli.** Potong klip dan atur volume hanya
  menyimpan jendela waktu dan penguatan, lalu klip dinormalisasi ulang dari
  file upload asli. Potongan bisa dikembalikan kapan saja.
- Satu asisten bekerja per proyek, dan paling banyak dua proyek sekaligus
  di satu server. Menghapus proyek menghentikan asistennya lebih dulu.
- Riwayat percakapan disimpan per proyek di database SQLite Rangkai dan ikut
  terhapus bersama proyeknya. API key tidak pernah dikirim ke browser atau ditulis ke log.
- **Reverse proxy.** Aktivitas asisten dikirim lewat Server-Sent Events
  (`GET /api/projects/{id}/agent/stream`). Proxy di depan Rangkai harus
  meneruskannya tanpa buffer: Traefik (Dokploy) sudah begitu secara bawaan;
  untuk nginx, server sudah mengirim `X-Accel-Buffering: no`, atau matikan
  `proxy_buffering` untuk lokasi itu. Server mengirim ping setiap 15 detik,
  jadi batas idle proxy minimal 30 detik sudah aman. Bila stream tetap
  tertahan, UI otomatis pindah ke polling.

Rincian rute ada di [docs/api.md](docs/api.md#asisten-ai).

## Struktur

```
cmd/server/        → entry point (main.go)
internal/agent/    → Asisten AI: loop percakapan dengan model, alat baca, usulan aksi, dan event untuk UI
internal/ai/       → client API kompatibel OpenAI (transkrip Whisper, penilaian sambungan, urutan lanjutan klip, dan chat asisten)
internal/api/      → HTTP handler (kontrak: docs/api.md)
internal/combo/    → menghitung kombinasi Hook × Body × CTA
internal/config/   → konfigurasi dari environment variable dan file .env
internal/dedup/    → menandai klip yang rekamannya sama
internal/disk/     → membaca sisa ruang disk
internal/eval/     → evaluasi AI yang dijalankan manual (docs/eval.md)
internal/media/    → ffprobe, pangkas jeda, kenyaringan, normalisasi, sidik jari, cek visual, gerakan, concat, render draf, burn subtitle
internal/score/    → turunan kombinasi dan pasangan klip, verifikasi kutipan, rumus skor AI, urutan saran, kemiripan klip, titik potong, dan ranking draf
internal/storage/  → letak file di folder data
internal/store/    → database SQLite (tanpa CGO) yang sekaligus menjadi antrian
internal/subtitle/ → memecah transkrip jadi baris subtitle, menulis ASS/SRT
internal/timeline/ → efek kamera dan transisi draf
internal/worker/   → goroutine yang memproses klip, membuat transkrip, menilai sambungan klip dengan AI, dan merender output
web/static/        → UI tanpa framework, di-embed ke binary
  css/             → gaya per bagian halaman
  js/              → modul JavaScript; pages/project/ berisi kombinasi, pemutar, draf, hasil, dan asisten
```

Antrian memakai kolom status di database, jadi pekerjaan tidak hilang walau
server di-restart. Pekerjaan yang terputus karena server mati dicoba ulang
paling banyak 3 kali; setelah itu ditandai gagal supaya satu file rusak tidak
membuat server crash terus-menerus.

## Rencana

1. **Fase 1** (selesai): upload klip, proses tiap klip sekali, render semua kombinasi, unduh ZIP
2. **Fase 2**: pangkas jeda, kenyaringan dua tahap, deteksi duplikat, batas
   percobaan ulang, jeda antrian saat disk penuh, transkrip Whisper + subtitle
   otomatis (selesai)
3. **Fase 3**: AI menilai kecocokan sambungan antar klip, lalu kamu pilih sendiri video yang disimpan (selesai)
4. **Fase 4**: [Virtual Timeline](docs/virtual-timeline.md), preview langsung,
   penyuntingan per draf, [penyusunan draf oleh AI dan ranking](docs/ranking.md),
   lalu ekspor pilihan (selesai)
5. **Rencana lanjutan** — generator naskah, caption/hashtag sosmed, BGM ducking
6. **Terakhir**: Dockerfile untuk deploy di Dokploy

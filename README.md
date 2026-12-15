# Rangkai

Aplikasi untuk merangkai klip **Hook + Body + CTA** menjadi semua kombinasi video
(misalnya 3 × 3 × 3 = 27 video), lengkap dengan subtitle otomatis dari
transkrip Whisper. AI menilai apakah ucapan antar klip di setiap video
nyambung, lalu kamu sendiri yang memilih video mana yang disimpan.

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
   **Kombinasi**. Sebelum itu panel hanya menampilkan jumlah kombinasi yang
   bisa dibuat, dan AI belum menilai apa pun. Setelah disusun, bila penilaian
   AI aktif, AI menilai sambungan dan mengurutkan lanjutan satu per satu
   (kemajuannya tampil di panel), dan daftar kombinasi teratas diurutkan dari
   yang paling nyambung.
4. Klik **Putar** pada kombinasi untuk menonton pratinjaunya tanpa render:
   klip disambung apa adanya (tanpa encode, sama dengan hasil akhir kecuali
   subtitle), bisa digeser, dan titik sambungannya ditandai beserta nilai AI.
   **Putar sambungan** memutar 2 detik sebelum sampai 2 detik sesudah
   sambungan. Transkrip tampil sebagai subtitle pratinjau bila ada.
5. Centang kombinasi yang diinginkan lalu klik **Render yang dicentang**
   (atau **Render semua**). Video dirender satu per satu sesuai urutan yang
   dicentang, dan panel menampilkan berapa yang masih antre serta yang akan
   dirender berikutnya.

   Bila ada klip yang ditandai **Mirip H1** (rekaman yang sama diupload dua
   kali), hapus salah satunya atau klik **Bukan duplikat** dulu.
6. Tonton hasilnya di browser. Bila penilaian AI aktif, setiap video diberi
   label **Cocok**, **Cek dulu**, atau **Tidak cocok** beserta alasannya, dan
   yang paling cocok tampil paling atas.
7. Klik **Simpan** atau **Buang** per video (atau **Simpan semua yang cocok**),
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
| `RANGKAI_LLM_MODEL` | kosong | Model chat untuk menilai kecocokan sambungan antar klip (butuh `RANGKAI_STT_MODEL` juga) dan untuk [Asisten AI](#asisten-ai), misalnya `cx/gpt-6-luna` |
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
Pratinjau (`GET .../preview`) yang diminta dari situs lain hanya dilayani
dari cache, jadi halaman lain tidak bisa memicu ffmpeg.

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

**Cek visual**. Setelah normalisasi dibuat kartu visual 2×2 (empat cuplikan
gambar) per klip, dan diperiksa apakah awal klip gelap/hitam atau akhirnya
gambar diam. Hasilnya hanya peringatan di kartu klip; tidak memengaruhi skor
AI maupun render, dan bila gagal klip tetap siap. Klip lama dicek belakangan
oleh worker setelah semua klip dan output selesai.

**Render** (per kombinasi). Klip yang sudah dinormalisasi disambung dengan
demuxer concat FFmpeg (`-c copy`), jadi satu video selesai dalam hitungan detik.

**Pratinjau** (per kombinasi, tanpa render). Tombol **Putar** menyambung
klip ternormalisasi dengan cara yang sama (`-c copy`, tanpa subtitle) ke file
cache di `data/projects/<id>/previews/`. Permintaan berikutnya memakai file
itu; klip yang dinormalisasi ulang otomatis memakai file baru. Paling banyak
dua pratinjau dirakit bersamaan, cache dibatasi 40 file per proyek, dan
seluruh cache proyek dihapus saat salah satu kliknya dihapus. Subtitle
pratinjau dikirim terpisah sebagai WebVTT dari transkrip yang sudah diedit.

Render bisa untuk semua kombinasi atau hanya yang dicentang. Output diantrikan
sesuai urutan yang dicentang (tanpa centang: urutan saran AI bila aktif), dan
render berikutnya masuk di belakang antrian. Output kombinasi
lain yang sudah ada tidak disentuh. Bila kombinasi lama tidak berlaku lagi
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

Butuh `RANGKAI_LLM_MODEL` **dan** `RANGKAI_STT_MODEL`, karena yang dinilai
adalah transkrip ucapan setiap klip.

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
- **Tidak dinilai**: salah satu klip tidak punya suara, tidak berisi ucapan
  (misalnya B-roll), transkripnya gagal, atau klipnya gagal diproses.
- **Menunggu AI…** dan **Gagal dinilai** untuk yang belum selesai atau gagal.

Video langsung diberi label **Tidak cocok** begitu sambungan yang sudah
dinilai terbukti buruk, walau sambungan lain di video itu belum selesai
dinilai atau tidak bisa dinilai.

Alasan selalu berupa judul masalah dan kutipan, misalnya
`H1 → B2: Merujuk hal yang belum disebut: “nah yang tadi aku bilang”`.
Kutipan diambil dari transkrip asli, bukan dari tulisan AI, jadi ejaan dan
tanda bacanya sama dengan transkrip. Rinciannya ada di
[docs/api.md](docs/api.md#penilaian-ai).

**AI juga mengurutkan lanjutan.** Untuk setiap hook, semua body dikirim
sekaligus dan AI memberi nilai **kuat**, **cukup**, atau **lemah** beserta
alasan singkat dan kutipan; begitu juga setiap body terhadap semua CTA. Itu
satu panggilan per klip asal (proyek 5 × 5 × 5: 10 panggilan tambahan).
Nilai `kuat` atau `lemah` tanpa kutipan yang terbukti ada di transkrip
diturunkan ke `cukup`. Hasilnya menjadi **kecocokan** setiap kombinasi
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
- **Lonjakan sekali setelah upgrade.** Karena proyek yang belum dirender kini
  juga dinilai, start pertama versi ini menilai semua proyek yang sudah ada
  (terbaru dulu), termasuk yang belum pernah dirender. Jumlah panggilannya sama
  dengan bila setiap proyek di-Render semua, ditambah urutan lanjutan; hasil
  yang sudah ada tetap dipakai ulang. Kosongkan `RANGKAI_LLM_MODEL` sementara
  bila belum ingin membayar biaya itu.
- Video yang salah satu kliknya gagal diproses atau ditandai duplikat kini
  tampil tanpa label AI (sebelumnya **Tidak dinilai** atau **Menunggu AI…**),
  karena kombinasinya tidak ikut dinilai. Video usang yang disimpan juga
  tampil tanpa label AI.
- Hasil disimpan per isi teks, jadi dipakai ulang juga di proyek lain.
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
  tidak ada panggilan AI untuk sambungan yang kliknya sudah dihapus.
- Tanpa LLM, tab, Simpan/Buang, dan ZIP pilihan tetap berfungsi; hanya label
  AI yang tidak tampil.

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
  ulangi transkrip, susun atau render kombinasi, tandai video Simpan/Buang).
  Usulan tampil sebagai kartu dengan tombol **Jalankan** dan **Batal**, dan
  baru dijalankan setelah kamu menekan Jalankan. **Hentikan** menghentikan
  asisten kapan saja.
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
internal/media/    → ffprobe, pangkas jeda, kenyaringan, normalisasi, sidik jari, cek visual, concat, burn subtitle
internal/score/    → turunan kombinasi dan pasangan klip, verifikasi kutipan, rumus skor AI, dan urutan saran
internal/storage/  → letak file di folder data
internal/store/    → database SQLite (tanpa CGO) yang sekaligus menjadi antrian
internal/subtitle/ → memecah transkrip jadi baris subtitle, menulis ASS/SRT
internal/worker/   → goroutine yang memproses klip, membuat transkrip, menilai sambungan klip dengan AI, dan merender output
web/static/        → UI (HTML/JS/CSS biasa, di-embed ke binary)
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
4. **Prioritas berikutnya** — [Virtual Timeline](docs/virtual-timeline.md),
   preview langsung, dan penyuntingan per draf. Lanjutkan dengan
   [penyusunan draf oleh AI dan ranking](docs/ranking.md), lalu ekspor pilihan.
5. **Rencana lanjutan** — generator naskah, caption/hashtag sosmed, BGM ducking
6. **Terakhir**: Dockerfile untuk deploy di Dokploy

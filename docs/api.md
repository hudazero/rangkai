# Kontrak API

Semua endpoint ada di bawah `/api`. Request dan response memakai JSON, kecuali
upload (multipart) dan unduhan file (video / ZIP).

Error selalu berbentuk:

```json
{ "error": "pesan yang bisa ditampilkan ke pengguna" }
```

| Status | Arti |
|---|---|
| 400 | Input tidak valid |
| 403 | Permintaan yang mengubah data dikirim dari origin lain, atau header `Host` tidak diizinkan (lihat di bawah) |
| 404 | Proyek / klip / output tidak ditemukan |
| 409 | Aksi belum bisa dilakukan pada kondisi sekarang (mis. klip masih diproses), atau file yang diupload sama persis dengan klip lain |
| 413 | Upload terlalu besar |
| 429 | Asisten AI sedang dipakai di terlalu banyak proyek, atau terlalu banyak tab membuka stream asisten (lihat [Asisten AI](#asisten-ai)) |
| 503 | Asisten AI tidak aktif di server ini (lihat [Asisten AI](#asisten-ai)) |
| 507 | Ruang disk server tidak cukup untuk upload ini |

**Proteksi lintas origin.** Permintaan `POST`, `PUT`, dan `DELETE` yang
dikirim browser dari origin lain ditolak dengan `403` →
`{ "error": "Permintaan lintas situs ditolak." }`. Ini memakai proteksi
bawaan Go (`http.CrossOriginProtection`) yang membaca header
`Sec-Fetch-Site` atau `Origin`. Yang diloloskan hanya permintaan dari origin
yang sama (host dan port sama), jadi halaman dari port atau subdomain lain
pada situs yang sama juga ditolak, misalnya aplikasi lain di
`http://localhost:3000` yang memanggil Rangkai di `:8080`, atau aplikasi lain
di subdomain lain pada domain Dokploy yang sama. Akibatnya halaman web lain
yang terbuka di browser tidak bisa memicu render, memicu panggilan AI,
mengirim pesan ke Asisten AI atau menyetujui usulannya, mengubah pilihan,
atau menghapus proyek. UI Rangkai sendiri (origin yang
sama) dan semua `GET`/`HEAD` tidak terpengaruh. curl, skrip, atau klien lain
yang tidak mengirim header `Origin` maupun `Sec-Fetch-Site` tetap bisa
memanggil semua endpoint.

**Pemeriksaan Host (DNS rebinding).** Semua request, termasuk `GET`, ditolak
dengan `403` → `{ "error": "Host tidak diizinkan. ..." }` bila header `Host`
bukan host yang diizinkan. Tanpa ini, domain penyerang yang diarahkan ke
`127.0.0.1` menjadi se-origin dengan server, sehingga halamannya bisa membaca
semua data dan lolos proteksi lintas origin. Yang selalu diizinkan:
`localhost`, `*.localhost`, dan alamat IP apa pun (misalnya `127.0.0.1`,
`[::1]`, atau IP LAN), karena alamat IP tidak bisa dipakai untuk rebinding.
Nama host lain harus didaftarkan di `RANGKAI_ALLOWED_HOSTS` (dipisah koma;
`.contoh.com` juga mencocokkan semua subdomain; `*` mematikan pemeriksaan).
Host dari `RANGKAI_ADDR` yang berupa nama ikut diizinkan otomatis.

## Objek

Id selalu naik dan tidak pernah dipakai ulang setelah dihapus, jadi tautan
lama tidak akan menunjuk ke klip atau video lain.

### Project

```json
{
  "id": 1,
  "name": "Serum Glow",
  "width": 1080,
  "height": 1920,
  "fps": 30,
  "trim_silence": true,
  "created_at": "2026-12-14T09:00:00.000Z",
  "arranged_at": "2026-12-14T09:05:00.000Z"
}
```

- `arranged_at`: waktu proyek pertama kali disusun (tombol "Susun
  kombinasi", lihat [`POST /api/projects/{id}/arrange`](#post-apiprojectsidarrange),
  atau Render pertama); `null` bila belum pernah.

Ukuran, FPS, dan `trim_silence` ditentukan saat proyek dibuat dan tidak bisa
diubah, karena setiap klip dinormalisasi memakai pengaturan itu.

- `trim_silence`: pangkas jeda senyap di awal dan akhir setiap klip. Paling
  banyak 25% durasi klip yang dipangkas, dan minimal 1 detik tetap tersisa.

### Clip

```json
{
  "id": 7,
  "project_id": 1,
  "segment": "hook",
  "position": 1,
  "label": "H1",
  "original_name": "hook-senyum.mp4",
  "size_bytes": 10485760,
  "status": "ready",
  "error": "",
  "duration_sec": 4.53,
  "src_width": 1080,
  "src_height": 1920,
  "src_fps": 29.97,
  "has_audio": true,
  "trim_start_sec": 0.65,
  "trim_end_sec": 0.4,
  "loudness_lufs": -21.3,
  "duplicate_of": null,
  "duplicate_ignored": false,
  "transcript_status": "done",
  "transcript_lang": "id",
  "transcript_segments": [
    { "start": 0.0, "end": 2.1, "text": "Kulitku kusam banget dulu" },
    { "start": 2.1, "end": 4.5, "text": "sampai coba serum ini" }
  ],
  "transcript_error": "",
  "transcript_edited": false,
  "visual_checked": true,
  "black_start": false,
  "frozen_end": false,
  "has_card": true,
  "visual_error": "",
  "edit_start": null,
  "edit_end": null,
  "edit_gain_db": 0,
  "src_duration": 5.58,
  "created_at": "..."
}
```

- `segment`: `hook` | `body` | `cta`
- `label`: huruf segmen + nomor urut (`H1`, `B2`, `C3`). Nomor tidak bergeser saat klip lain dihapus.
- `status`: `uploading` → `queued` → `processing` → `ready` | `failed`
- `error`: alasan gagal, termasuk pesan ffmpeg/ffprobe. Path folder data server
  dibuang, jadi yang tersisa hanya path relatif seperti `projects/1/uploads/4.mp4`.
- `duration_sec`: durasi klip hasil normalisasi, yaitu setelah jeda dipangkas.
- `trim_start_sec`, `trim_end_sec`: jeda senyap yang dipangkas dari awal dan
  akhir file asli (0 bila tidak ada, atau bila `trim_silence` proyek mati).
- `loudness_lufs`: kenyaringan audio asli. Saat normalisasi semua klip
  disamakan ke sekitar −14 LUFS, supaya volume tidak naik-turun antar
  segmen. `null` bila klip tanpa audio atau senyap.
- `duplicate_of`: id klip lama di proyek yang sama yang rekamannya sama
  (misalnya video yang sama diekspor ulang atau dikirim ulang lewat WhatsApp).
  Dideteksi dari sidik jari gambar dan suara setelah klip selesai diproses.
  Selama ada klip dengan `duplicate_of`, proyek tidak bisa dirender.
- `duplicate_ignored`: pengguna sudah menandai klip ini "bukan duplikat",
  jadi klip ini tidak akan ditandai lagi.
- `transcript_status`: transkrip suara untuk subtitle.
  - `none`: belum dibuat (STT mati, atau klip siap sebelum STT diaktifkan)
  - `queued` → `processing` → `done` | `failed`
  - `skipped`: klip tidak punya audio, jadi tidak perlu subtitle
  Transkrip dibuat otomatis setelah klip siap bila `RANGKAI_STT_MODEL` diisi.
- `transcript_lang`: kode bahasa hasil deteksi (`id`, `en`, ...).
- `transcript_segments`: kalimat beserta waktunya (detik, dihitung dari awal
  klip hasil normalisasi). Bagian yang kemungkinan hanya bunyi tanpa ucapan
  (halusinasi Whisper) sudah dibuang. Selalu array, kosong bila belum ada.
- `transcript_error`: alasan transkrip gagal.
- `transcript_edited`: teksnya sudah diedit manual lewat
  `PUT /api/clips/{id}/transcript`. Memproses ulang klip atau mengulang
  transkrip mengganti hasil edit ini.
- `visual_checked`: cek visual sudah dijalankan untuk klip ini. Cek berjalan
  setelah klip selesai dinormalisasi; klip lama dicek belakangan oleh worker
  dengan prioritas paling rendah (setelah klip dan output).
- `black_start`: awal klip (1 detik pertama) gelap atau hitam.
- `frozen_end`: akhir klip (1,5 detik terakhir) gambarnya diam.
  `black_start` dan `frozen_end` hanya peringatan; tidak memengaruhi skor AI
  maupun render.
- `has_card`: kartu visual 2×2 (empat cuplikan gambar di 12/37/62/87% durasi)
  tersedia di `GET /api/clips/{id}/card`.
- `visual_error`: alasan cek visual gagal, tanpa path folder data server, atau
  `""`. Kegagalan ini tidak membuat klip gagal dan tidak diulang otomatis.
- `edit_start`, `edit_end`: potongan manual dari [Asisten AI](#asisten-ai),
  dalam detik di file asli. `null` berarti otomatis (awal atau akhir file).
  Bila salah satunya terisi, pemangkasan jeda senyap otomatis tidak dipakai.
  File upload asli tidak pernah diubah, jadi potongan bisa dikembalikan.
- `edit_gain_db`: penguatan volume tambahan (−12 sampai +6 dB) di atas
  normalisasi kenyaringan. `0` berarti tidak ada.
- `src_duration`: durasi file asli. `0` untuk klip lama yang belum diproses
  ulang sejak field ini ada.

Mengubah potongan atau volume memproses ulang klip itu, lalu mengantrekan ulang
output yang memakainya, termasuk output yang sedang dirender (`render_rev`
naik). Transkrip ikut diulang bila bagian file yang dipakai berubah; bila
hanya volume yang diubah, transkrip lama dipertahankan.

Klip yang gagal diproses otomatis dicoba ulang setelah server restart, paling
banyak 3 kali. Bila cara pemrosesan klip berubah di versi server yang baru,
klip lama dan output yang memakainya diproses ulang otomatis saat server start.

### Output

```json
{
  "id": 12,
  "project_id": 1,
  "hook_clip_id": 7,
  "body_clip_id": 9,
  "cta_clip_id": 11,
  "label": "H1-B1-C1",
  "filename": "serum-glow_H1-B1-C1.mp4",
  "status": "done",
  "error": "",
  "duration_sec": 21.4,
  "size_bytes": 20971520,
  "subtitles": true,
  "pick": "none",
  "stale": false,
  "render_rev": 2,
  "ai": {
    "state": "unsure",
    "score": 55,
    "pairs": ["7-9", "9-11", "7-11"],
    "kecocokan": 0.5,
    "cek_dulu": true
  },
  "created_at": "...",
  "updated_at": "..."
}
```

- Klip yang tidak dipakai bernilai `null` (kombinasi dua segmen).
- `status`: `queued` → `rendering` → `done` | `failed`
- `subtitles`: transkrip setiap klip dibakar ke video. Output bersubtitle
  menunggu sampai transkrip semua kliknya selesai, lalu otomatis dirender ulang
  setiap kali transkrip salah satu kliknya diedit atau diulang.
- `pick`: pilihanmu atas video ini: `none` (belum dipilih), `keep`
  (disimpan), atau `drop` (dibuang). Selalu ada; default `none`. Diubah lewat
  `POST /api/projects/{id}/picks`. Mengubah pilihan tidak mengubah
  `updated_at`, jadi video yang sedang diputar tidak dimuat ulang. Video yang
  dibuang tidak dihapus dan tetap masuk ZIP "Unduh semua".
- `render_rev`: naik setiap kali output ini diantrikan ulang (render ulang
  karena gagal, pilihan `subtitles` berubah, transkrip kliknya diedit, atau
  kliknya dipotong). Mulai dari 0 untuk output baru. UI memakainya untuk
  mengenali video yang dirender ulang (mis. setelah usulan Asisten AI
  dijalankan).
- `stale`: kombinasi video ini tidak berlaku lagi, karena ada segmen yang
  dulu kosong kini terisi (mis. CTA ditambahkan ke proyek dua segmen) atau
  sebaliknya. Yang dihitung adalah kombinasi dari **semua** klip proyek,
  termasuk yang masih diproses, gagal, atau ditandai duplikat, jadi klip yang
  diproses ulang tidak membuat output usang. Output usang dihapus saat Render
  berikutnya, kecuali yang `pick`-nya `keep` (lihat
  [Render](#post-apiprojectsidrender)).
- `ai`: penilaian AI atas sambungan antar klip di video ini, atau `null` bila
  penilaian AI mati, outputnya `stale`, atau salah satu kliknya gagal
  diproses / ditandai duplikat (kombinasinya tidak ikut dinilai; lihat
  [Penilaian AI](#penilaian-ai)).
  - `state`: `good` | `unsure` | `bad` | `pending` | `failed` | `unscored`
  - `score`: 0–100 untuk `good`/`unsure`/`bad`; `null` untuk state lain.
    Bila video sudah `bad` padahal sebagian pasangannya belum selesai
    dinilai, skornya dihitung dari pasangan yang sudah dinilai saja.
  - `pairs`: kunci pasangan klip di video ini, dalam urutan putar, lalu cek
    fakta H…C untuk video tiga segmen. Rinciannya ada di `ai_pairs` pada
    `GET /api/projects/{id}`.
  - `creative` adalah skor kreatif gabungan pada skala 100. Field ini muncul
    jika semua klip memiliki nilai kreatif. Aspek yang dihitung meliputi
    daya tarik, komposisi, potensi retensi, serta kekuatan pembuka untuk Hook.
  - `visual_only` bernilai `true` bila setidaknya satu klip menggunakan bukti
    visual saja. Field ini dihilangkan bila nilainya `false`.
  - `kecocokan`: −1 sampai 1, rata-rata nilai urutan lanjutan setiap
    sambungan berurutan di video ini (`kuat` +1, `cukup` 0, `lemah` −1),
    dibulatkan 2 desimal. Video tiga segmen punya dua sambungan (H → B,
    B → C), video dua segmen satu. Sambungan yang belum diurutkan atau
    `tak_dinilai` tidak dihitung; `null` bila tidak ada yang terhitung.
    Terpisah dari `score` (lihat [Urutan lanjutan](#urutan-lanjutan)).
  - `cek_dulu`: urutan lanjutan menilai salah satu sambungan video ini `kuat`,
    tetapi penilaian pasangan menemukan masalah pada sambungan yang sama
    (`konflik` pada item slot). UI menampilkannya sebagai **"Periksa
    sambungan"**, berbeda dari state `unsure` yang berlabel "Cek dulu".

### Penilaian AI

Server mengaktifkan penilaian bila `RANGKAI_AI_BASE_URL` dan
`RANGKAI_LLM_MODEL` dikonfigurasi. `RANGKAI_STT_MODEL` mengaktifkan
transkripsi otomatis secara terpisah.

**Perilaku API saat ini.** Server membentuk kombinasi dengan satu klip per
bagian yang terisi, mengikuti urutan Hook → Body → CTA. Klip gagal dan
duplikat tidak ikut dalam saran. AI menilai pasangan klip dan mengurutkan
kandidat lanjutan. Saran (`ai_slots`, `ai_combos`) tersedia sebelum render.
Format draf [Virtual Timeline](virtual-timeline.md) dan penyusunan oleh AI
dengan beberapa Body masih dalam [roadmap](ranking.md). Preview dan render
saat ini tetap memakai kunci kombinasi klasik.

Penilaian pasangan mencakup dua jenis pemeriksaan.

- **sambung**: dua klip yang diputar berurutan (H → B, B → C, atau dua segmen
  apa pun pada proyek dua segmen). Kuncinya `"<id klip pertama>-<id klip kedua>"`,
  labelnya mis. `H1 → B2`.
- **fakta**: hook dan CTA pada video tiga segmen, untuk mencari produk atau
  fakta yang bertentangan walau masing-masing nyambung dengan body. Labelnya
  mis. `H1 … C2`.

Hasil pasangan dipakai bersama oleh kombinasi yang memuatnya. Proyek
5×5×5 memiliki 125 kombinasi dan 75 pasangan unik. Kunci cache memakai
versi penilaian dan teks yang dinormalisasi. Untuk sambungan dengan bukti
visual, kunci juga memperhitungkan revisi dan analisis klip serta penggunaan
gambar langsung.

Jika salah satu transkrip tidak tersedia, sambungan dapat dinilai dari
deskripsi visual kedua klip. Pemeriksaan fakta ucapan memerlukan dua
transkrip. Pasangan fakta yang dilewati karena hanya ada bukti visual
tidak menghalangi penilaian sambungan lain dalam kombinasi.

Untuk skor pasangan, model mengusulkan kode masalah beserta bukti. Server
memvalidasi bukti terhadap deskripsi visual untuk `visual_putus` dan
transkrip untuk kode lain, lalu menghitung skor. Dalam pencocokan kata, huruf besar
diabaikan, tanda baca dan peralihan huruf–angka dianggap pemisah kata, dan
jumlah spasi tidak berpengaruh. Jadi `Rp99.000` dan `Rp 99.000` dianggap sama,
tetapi `Rp99000` dan `Rp99.000`, `skincare` dan `skin care`, atau `ecommerce`
dan `e-commerce` tidak, dan potongan kata seperti `ser` dari `serum` tidak
dianggap ada. Ejaan dan tanda baca kutipan mengikuti sumber yang cocok.

| Kode | Berlaku untuk | Bobot | Judul di alasan |
|---|---|---|---|
| `visual_putus` | sambung | 25 | Sambungan visual perlu dicek (deskripsi AI) |
| `produk_beda` | sambung, fakta | 100 (berat) | Produk berbeda |
| `fakta_bertentangan` | sambung, fakta | 100 (berat) | Fakta bertentangan |
| `rujukan_hilang` | sambung | 45 | Merujuk hal yang belum disebut |
| `janji_tak_terjawab` | sambung | 35 | Janji pembuka tidak dilanjutkan |
| `pembuka_ganda` | sambung | 25 | Pembukaan dobel |
| `penutup_dini` | sambung | 25 | Sudah menutup sebelum selesai |
| `pengulangan` | sambung | 25 | Kalimat diulang |

- `score = max(0, 100 − jumlah bobot)`. Untuk video, bobot semua pasangannya
  dijumlahkan.
- `bad` bila ada kode berat atau skor < 50; `unsure` bila skor < 80; selain
  itu `good`.
- Bobot dan ambang dihitung saat data dibaca, jadi bisa berubah antar versi
  server tanpa menilai ulang lewat AI.

Arti `state`, untuk pasangan maupun video:

| `state` | Label di UI | Arti |
|---|---|---|
| `good` | Cocok | Tidak ada masalah yang terbukti dari kutipan |
| `unsure` | Cek dulu | Ada masalah ringan |
| `bad` | Tidak cocok | Ada masalah berat, atau skornya di bawah 50 |
| `pending` | Menunggu AI… | Klip masih diproses, transkrip belum selesai, atau antri dinilai AI |
| `failed` | Gagal dinilai | AI tidak memberi jawaban yang bisa dipakai, menolak isi pasangan ini, atau pasangan ini 3 kali berturut-turut kena timeout / error 5xx atau 408 dari layanan AI. Dicoba lagi saat Render atau saat server restart |
| `unscored` | Tidak dinilai | Bukti untuk pemeriksaan ini tidak cukup atau ada klip yang gagal diproses |

Bendera `cek_dulu` pada `outputs[].ai` dan `ai_combos[].ai` ditampilkan
terpisah dari label state di atas:

| Field | Label di UI | Arti |
|---|---|---|
| `cek_dulu: true` | Periksa sambungan | Urutan lanjutan bilang `kuat`, tetapi penilaian pasangan menemukan masalah pada sambungan itu |

State video diambil dari pasangannya:

1. `bad` bila pasangan yang sudah dinilai saja sudah cukup untuk `bad` (ada
   kode berat, atau skor gabungannya di bawah 50), walau pasangan lain masih
   `pending`, `failed`, atau `unscored`. Video yang pasti tidak cocok langsung
   terlihat tanpa menunggu semua pasangannya.
2. Selain itu, prioritasnya `unscored` > `failed` > `pending` > hasil skor
   gabungan.

Penilaian berjalan di latar belakang, satu pasangan sekaligus, dan tidak
pernah menahan render. Urutan lanjutan (di bawah) dikerjakan lebih dulu
daripada pasangan, supaya saran cepat muncul.

- Bila layanan AI membatasi permintaan (429), menolak API key, alamat atau
  modelnya tidak dikenal, atau tidak terjangkau (koneksi gagal), semua
  penilaian dijeda sekitar 2 menit lalu dilanjutkan otomatis (lihat
  `ai_paused`). Gangguan ini tidak dihitung ke pasangan mana pun, jadi tidak
  ada pasangan yang ditandai `failed` karenanya.
- Bila satu pasangan terlalu lama dijawab (timeout, atau status 408 / 504 /
  524), kegagalan itu selalu dihitung ke pasangan tersebut. Error 5xx lain
  (500, 502, 503, …) hanya dihitung bila layanan AI terbukti sehat: panggilan
  AI sebelumnya terjawab, atau pasangan lain sudah dijawab sejak kegagalan
  terakhir pasangan ini. Bila tidak, error itu dianggap gangguan layanan dan
  hanya menjeda penilaian. Selama hitungannya belum tiga, semua penilaian dijeda
  sekitar 2 menit (lihat `ai_paused`), lalu pasangan itu dipindah ke belakang
  antrean sehingga pasangan lain dinilai lebih dulu. Pada kegagalan ketiga
  yang dihitung berturut-turut, pasangan itu ditandai `failed` tanpa jeda dan penilaian
  lanjut ke pasangan lain, supaya satu pasangan bermasalah tidak menahan
  semuanya. Hitungan ini hanya disimpan di memori, jadi mulai dari nol lagi
  setelah server restart. Seperti `failed` lainnya, pasangan itu dicoba lagi
  saat Render atau saat server restart.
- Bila hasil penilaian gagal disimpan ke database, penilaian juga dijeda
  sekitar 2 menit supaya AI tidak terus dipanggil untuk hasil yang tidak bisa
  disimpan.
- Menghapus proyek atau klip membuat antrean penilaian dipindai ulang, jadi
  tidak ada panggilan AI untuk pasangan yang kliknya sudah dihapus.

Aturan jeda, timeout, dan "dicoba lagi saat Render atau restart" di atas
berlaku sama untuk urutan lanjutan.

### Urutan lanjutan

AI mengurutkan kandidat **lanjutan** dari bagian berikutnya. Satu klip asal
beserta kandidatnya disebut **slot**. Untuk `H1`, misalnya, AI membandingkan
kandidat Body yang bisa dinilai dalam satu permintaan. Proyek H × B × C
memiliki H + B slot. Proyek dua bagian memiliki satu slot per klip asal.

- Nilai: `kuat` (sambungannya jelas, mis. body menjawab pertanyaan di akhir
  hook), `cukup` (wajar, tanpa sambungan khusus), `lemah` (terasa melompat),
  atau `tak_dinilai` (bukti tidak cukup atau kandidat tidak disebut AI).
- Kutipan dicocokkan ke transkrip atau deskripsi visual untuk sisi tanpa transkrip.
  `kuat` wajib punya kutipan di klip asal dan kandidat, `lemah` wajib punya
  kutipan di kandidat; bila buktinya tidak ditemukan nilainya turun ke
  `cukup` (`diturunkan: true`) dan alasannya dikosongkan.
- Model menerima bagian akhir klip asal dan bagian awal setiap kandidat,
  beserta deskripsi visual yang tersedia. Server mengacak urutan kandidat
  secara konsisten untuk input yang sama dan menyamarkan label klip.
- Slot dengan lebih dari 16 kandidat yang siap tidak diurutkan (`unscored`).
- Slot menunggu (`pending`) selama klip atau transkripsi masih diproses.
  Perubahan kandidat atau bukti yang mengubah kunci input memicu pengurutan ulang.
- Hasil urutan **tidak** mengubah `score` dan `state`; hasilnya menjadi
  `kecocokan` dan `cek_dulu`.

Server mengurutkan `ai_combos` berdasarkan status (`good`, `unsure`,
`pending`, `unscored`, `failed`, `bad`), kemudian `kecocokan`, `score`,
dan `creative` dari tertinggi ke terendah. Nilai yang tidak tersedia
ditempatkan terakhir. Jika masih seri, server memakai urutan kombinasi awal.

Proyek 10 × 10 × 10 memiliki 300 pasangan unik dan 20 slot. Jumlah panggilan
model bergantung pada cache, analisis visual, ketersediaan bukti, dan percobaan
ulang. Pemeriksaan gambar langsung pada sambungan dibatasi pada dua kandidat
teratas per slot yang mendapat nilai `kuat` atau `cukup`.

## Endpoint

### `GET /api/health`
`200` →

```json
{
  "status": "ok",
  "ffmpeg": "ffmpeg version ...",
  "queue_paused": "",
  "disk_free_mb": 51200,
  "min_free_mb": 1024,
  "stt_enabled": true,
  "llm_enabled": true,
  "assistant_enabled": true
}
```

- `queue_paused`: alasan antrian dijeda (mis. disk hampir penuh), atau `""`
  bila berjalan normal. Antrian lanjut sendiri begitu ruang disk cukup lagi.
- `disk_free_mb`: sisa ruang disk di folder data; tidak ada bila gagal dibaca.
- `min_free_mb`: batas `RANGKAI_MIN_FREE_MB`; 0 berarti pengecekan disk mati.
- `stt_enabled`: transkrip dan subtitle tersedia (`RANGKAI_STT_MODEL` diisi).
- `llm_enabled` menunjukkan konfigurasi model untuk fitur AI. Penilaian
  visual bisa berjalan saat `stt_enabled` bernilai `false`.
- `assistant_enabled`: [Asisten AI](#asisten-ai) aktif (butuh
  `RANGKAI_AI_BASE_URL` dan `RANGKAI_LLM_MODEL`).

### `GET /api/projects`
`200` → `{ "projects": [Project, ...] }` (terbaru dulu)

### `POST /api/projects`
Body: `{ "name": "Serum Glow", "width": 1080, "height": 1920, "fps": 30, "trim_silence": true }`

- `name` wajib, maksimal 100 karakter
- `width`, `height`: genap, 240–4096
- `fps`: 1–120
- `trim_silence`: opsional, default `true`

`201` → Project

### `GET /api/projects/{id}`
`200` →

```json
{
  "project": Project,
  "clips": [Clip, ...],
  "outputs": [Output, ...],
  "queue_paused": "",
  "stt_enabled": true,
  "ai_scoring": true,
  "ai_paused": "",
  "ai_pairs": {
    "7-9": {
      "label": "H1 → B1",
      "kind": "sambung",
      "state": "unsure",
      "score": 55,
      "reasons": ["Merujuk hal yang belum disebut: “nah yang tadi aku bilang”"],
      "note": ""
    },
    "9-11": { "label": "B1 → C1", "kind": "sambung", "state": "good", "score": 100, "reasons": [], "note": "" },
    "7-11": { "label": "H1 … C1", "kind": "fakta", "state": "pending", "score": null, "reasons": [], "note": "Menunggu dinilai AI." }
  },
  "ai_ranking": true,
  "ai_slots": [SlotView, ...],
  "ai_combos": [ComboView, ...],
  "combo_total": 18,
  "arranged": true,
  "ai_progress": { "done": 9, "total": 12 },
  "ai_reviews": {},
  "queued_count": 3,
  "queued_next": "H2-B1-C1"
}
```

SlotView:

```json
{
  "clip_id": 7,
  "label": "H1",
  "next_segment": "body",
  "state": "ranked",
  "note": "",
  "items": [
    {
      "clip_id": 9,
      "label": "B1",
      "nilai": "kuat",
      "kutipan_a": "mau tahu rahasianya",
      "kutipan_b": "rahasianya ada di serum ini",
      "alasan": "Body langsung menjawab pertanyaan di akhir hook.",
      "diturunkan": false,
      "konflik": true
    },
    { "clip_id": 10, "label": "B2", "nilai": "cukup", "kutipan_a": "", "kutipan_b": "", "alasan": "Masih satu produk, tanpa sambungan khusus.", "diturunkan": false, "konflik": false },
    { "clip_id": 13, "label": "B3", "nilai": "tak_dinilai", "kutipan_a": "", "kutipan_b": "", "alasan": "Klip B3 tidak punya suara.", "diturunkan": false, "konflik": false }
  ]
}
```

ComboView:

```json
{
  "key": "7-9-11",
  "label": "H1-B1-C1",
  "clip_ids": [7, 9, 11],
  "output_id": 12,
  "output_status": "done",
  "output_subtitles": true,
  "ai": { "state": "unsure", "score": 55, "pairs": ["7-9", "9-11", "7-11"], "kecocokan": 0.5, "cek_dulu": true },
  "segments": [
    { "clip_id": 7, "label": "H1", "segment": "hook", "start": 0, "duration": 3.2 },
    { "clip_id": 9, "label": "B1", "segment": "body", "start": 3.2, "duration": 8.5 },
    { "clip_id": 11, "label": "C1", "segment": "cta", "start": 11.7, "duration": 4 }
  ],
  "cuts": [
    { "at": 3.2, "nilai": "kuat", "alasan": "Body langsung menjawab pertanyaan di akhir hook." },
    { "at": 11.7, "nilai": null, "alasan": null }
  ]
}
```

`queue_paused` dan `stt_enabled` sama dengan di `/api/health`, supaya UI bisa
menampilkan peringatan dan opsi subtitle tanpa memanggil endpoint lain.

- `ai_scoring` menunjukkan apakah [penilaian AI](#penilaian-ai) dikonfigurasi.
  Bila `false`, `ai_pairs` bernilai `{}` dan setiap `outputs[].ai`
  bernilai `null`. Pilihan Simpan/Buang dan ZIP pilihan tetap berfungsi.
- `ai_paused`: alasan penilaian AI sedang dijeda, diawali
  `"Penilaian AI dijeda: "`, atau `""` bila berjalan normal. Jeda berlangsung
  sekitar 2 menit lalu penilaian lanjut sendiri. Jeda terjadi bila:
  - layanan AI membatasi permintaan (429), API key ditolak, atau alamat /
    model tidak dikenal;
  - layanan AI tidak terjangkau (koneksi gagal);
  - satu pasangan terlalu lama dijawab (timeout, 408 / 504 / 524) atau
    mendapat error 5xx lain, selama hitungan kegagalannya belum tiga.
    Alasannya `AI terlalu lama menjawab…` untuk timeout dan 408 / 504 / 524,
    dan `layanan AI tidak terjangkau atau sedang bermasalah…` untuk 5xx
    lainnya. Pada kegagalan ketiga yang dihitung, pasangan itu ditandai
    `failed` tanpa jeda (lihat [Penilaian AI](#penilaian-ai));
  - hasil penilaian gagal disimpan ke database.
- `ai_pairs`: rincian setiap pasangan klip yang dirujuk `outputs[].ai.pairs`,
  dikirim sekali per proyek supaya respons tetap kecil walau videonya ratusan.
  - `label`: `H1 → B2` (sambung) atau `H1 … C2` (fakta).
  - `kind`: `sambung` | `fakta` (lihat [Penilaian AI](#penilaian-ai)).
  - `state`, `score`: seperti di `outputs[].ai`, tetapi untuk pasangan ini saja.
  - `reasons`: alasan berupa judul kode dan kutipan yang diambil dari
    transkrip asli (bukan tulisan LLM), mis.
    `Kalimat diulang: “kulit cerah” vs “kulit cerah”`. Kutipan lebih
    dari 60 karakter dipotong dengan `…`. Selalu array.
  - `note`: keterangan untuk state `pending`, `failed`, dan `unscored`, mis.
    `Menunggu transkrip H1.`, `Klip B2 tidak punya suara.`, atau
    `Penilaian AI gagal: …. Tekan Render untuk mencoba lagi.`; `""` bila
    sudah dinilai.
- `ai_ranking`: urutan lanjutan aktif (sama dengan `ai_scoring`, tetapi
  dihitung dari versi prompt urutan). Bila `false`, `ai_slots` bernilai `[]`.
- `ai_slots`: urutan lanjutan setiap klip asal (lihat
  [Urutan lanjutan](#urutan-lanjutan)), urut segmen lalu posisi klip. Selalu
  array; `[]` bila penilaian AI mati.
  - `next_segment`: segmen kandidat, `body` atau `cta`.
  - `state`: `ranked` (urutan tersedia) | `pending` | `failed` | `unscored`.
  - `note`: keterangan untuk state selain `ranked`, mis.
    `Menunggu diurutkan AI.`, `Menunggu transkrip B2.`,
    `Terlalu banyak kandidat (maksimal 16) untuk diurutkan AI.`, atau
    `Pengurutan AI gagal: …. Tekan Render untuk mencoba lagi.`
  - `items`: urut `kuat`, `cukup`, `lemah`, lalu `tak_dinilai`. Selalu
    array; kosong bila belum `ranked`. `kutipan_a` diambil dari klip asal,
    `kutipan_b` dari kandidat. `visual_a` atau `visual_b` bernilai `true`
    bila sisi terkait memakai deskripsi visual. Kutipan kosong ditulis `""`.
    `diturunkan` menandai nilai yang turun ke `cukup` karena buktinya tidak
    ditemukan. `konflik`: item `kuat`, tetapi penilaian pasangan
    `<asal> → <kandidat>` menemukan masalah.
- `ai_combos`: kombinasi yang bisa dirender, sudah diurutkan sebagai saran
  (lihat [Urutan lanjutan](#urutan-lanjutan)), maksimal 200 baris. Dikirim
  walau belum ada output dan walau penilaian AI mati (urutannya Hook → Body →
  CTA dan `ai` bernilai `null`), sehingga render sebagian selalu bisa
  dipakai. Kombinasi dengan klip yang masih diproses ikut dengan state
  `pending`; kombinasi dengan klip gagal atau duplikat tidak ikut.
  - `key`: kunci kombinasi untuk `combo_keys` pada Render.
  - `output_id`, `output_status`, `output_subtitles`: output kombinasi ini
    bila sudah pernah dirender; `null`, `""`, dan `false` bila belum.
  - `ai`: sama dengan `outputs[].ai`; `null` bila AI mati atau proyek belum
    disusun.
  - `segments`: timeline pratinjau, satu item per klip sesuai urutan putar.
    `start` dan `duration` dalam detik (dibulatkan ke milidetik), dari
    durasi klip ternormalisasi, jadi sama dengan video
    [pratinjau](#get-apiprojectsidpreviewcombokey). `null` bila ada klip yang
    belum `ready` (durasinya belum pasti).
  - `cuts`: sambungan antarklip, `len(clip_ids) - 1` item. `at` adalah detik
    titik sambungan (= `segments[i+1].start`). `nilai` (`kuat` | `cukup` |
    `lemah` | `tak_dinilai`) dan `alasan` diambil dari
    [urutan lanjutan](#urutan-lanjutan) klip asal sambungan itu; keduanya
    `null` bila sambungannya belum diurutkan AI (AI mati, proyek belum
    disusun, atau slot belum `ranked`). `null` bersama `segments`.
- `combo_total`: jumlah semua kombinasi saran; bisa lebih dari 200 (panjang
  `ai_combos`).
- `arranged`: proyek sudah disusun (`project.arranged_at` terisi) atau sudah
  punya output. Selama `false`, penilaian AI belum berjalan untuk proyek ini:
  `ai_pairs` bernilai `{}`, `ai_slots` bernilai `[]`, setiap `ai` bernilai
  `null`, dan `ai_combos` memakai urutan Hook → Body → CTA.
- `ai_progress`: kemajuan penilaian AI kombinasi saran. `total` = jumlah
  pasangan (`ai_pairs`) + slot urutan lanjutan (`ai_slots`); `done` = yang
  tidak lagi `pending` (sudah dinilai, tidak bisa dinilai, atau gagal).
  Jika tersedia, `visual_clips` menghitung klip dengan analisis visual.
  `ai_progress` bernilai `null` bila AI mati atau proyek belum disusun.
- `ai_reviews` memetakan ID klip ke hasil analisis yang tersedia untuk
  preview. Nilainya `null` jika belum ada ringkasan AI dan `{}` jika ringkasan
  belum memuat analisis visual. Entri dapat memuat `produk`, `kreatif`,
  `gerak`, `sinkronisasi`, `visual_saja`, dan `potongan`. Saran potongan
  berlaku pada klip terkait dan belum diterapkan ke kombinasi.
- `queued_count`: jumlah output berstatus `queued`.
- `queued_next`: label output yang akan dirender berikutnya (urutan antrian,
  lihat Render), atau `""` bila antrian kosong.

UI memanggil ini berulang (polling): tiap 1,5 detik selama ada klip atau
output yang masih diproses, dan tiap 5 detik selain itu. Hasil penilaian AI
muncul lewat polling yang sama.

### `POST /api/projects/{id}/arrange`
Tombol **Susun kombinasi** memanggil endpoint ini tanpa body. Server memeriksa
apakah kombinasi tersedia, menandai proyek sudah disusun, lalu membangunkan
worker. AI dapat mulai menilai kombinasi yang dibentuk server. Klien membaca
hasil bertahap melalui `ai_combos` di GET proyek. Permintaan ini tidak
memulai render dan tidak menghasilkan timeline dengan potongan khusus.

Pemanggilan ulang tidak mengubah `arranged_at`. Render juga menandai proyek
tersusun sehingga proyek lama yang sudah punya output tetap dapat dinilai.

`200` → `{ "arranged": true, "ai": true }`

- `ai` menunjukkan apakah [penilaian AI](#penilaian-ai) dikonfigurasi.
  Nilai `true` tidak menjamin penilaian sudah selesai. Jika `false`, kombinasi
  tetap tersedia sesuai urutan awal.

| Status | Pesan |
|---|---|
| 400 | `ID tidak valid.` |
| 403 | `Permintaan lintas situs ditolak.` |
| 404 | `Proyek tidak ditemukan.` |
| 409 | `Belum ada kombinasi. Isi minimal dua bagian (Hook, Body, CTA) dulu.` |

### `GET /api/projects/{id}/preview?combo=<key>`
Endpoint ini menyajikan MP4 gabungan (`video/mp4`) dari cache atau merakitnya
saat diminta. FFmpeg menyambung klip ternormalisasi dengan `-c copy` tanpa
encode ulang atau subtitle. Pemutaran langsung dari tiap klip di browser
direncanakan dalam [Virtual Timeline](virtual-timeline.md).

Endpoint mendukung Range (scrub), `Cache-Control: private, max-age=0,
must-revalidate`, dan `ETag` kuat dari nama file cache, jadi `If-Range`
tetap cocok walau waktu ubah file diperbarui saat dilayani.

- `combo`: `ai_combos[].key`. Hanya kombinasi saran (klip gagal dan duplikat
  tidak ikut).
- File disimpan di cache `projects/{id}/previews/` dengan nama
  `sha256(kunci)[:16].mp4`; kuncinya combo key + id, ukuran, dan waktu ubah
  file setiap klip ternormalisasi. Klip yang dinormalisasi ulang otomatis
  memakai file baru. Nama file tidak pernah berasal dari input.
- Permintaan pertama merakit file di goroutine request (bukan antrian
  render): permintaan ganda untuk kombinasi yang sama menunggu satu
  perakitan, paling banyak 2 perakitan berjalan bersamaan di seluruh server,
  dan satu permintaan dibatasi 30 detik.
- Cache dibatasi 40 file per proyek; yang paling lama tidak diakses dihapus
  lebih dulu. Seluruh cache proyek dihapus saat salah satu kliknya dihapus
  (dan bersama proyeknya). File sementara yang tertinggal dibersihkan saat
  server start.
- Permintaan yang ditandai browser berasal dari situs lain
  (`Sec-Fetch-Site: cross-site` atau `same-site`, misalnya `<video src>` di
  halaman lain) hanya dilayani dari cache: tidak merakit, tidak memangkas
  cache, dan tidak memperbarui waktu ubah. Bila belum ada di cache → `403`.

| Status | Pesan |
|---|---|
| 400 | `ID tidak valid.` / `Pilih kombinasi untuk pratinjau.` (tanpa `combo`) |
| 403 | `Pratinjau dari situs lain hanya dilayani bila sudah tersedia.` |
| 404 | `Proyek tidak ditemukan.` / `Kombinasi tidak ditemukan.` (key tidak pernah disebut di pesan) |
| 409 | `Klip belum selesai diproses.` (ada klip yang belum `ready` atau file ternormalisasinya belum ada) |
| 500 | `Gagal menyiapkan pratinjau.` (detail ffmpeg hanya dicatat di log server) |
| 503 | `Pratinjau sedang sibuk. Coba lagi sebentar.` (giliran perakitan tidak didapat dalam 30 detik) |

### `GET /api/projects/{id}/preview.vtt?combo=<key>`
Subtitle pratinjau (`text/vtt; charset=utf-8`, `Cache-Control: no-store`)
untuk ditampilkan sebagai `<track>` di atas video pratinjau, bukan dibakar.
Teksnya transkrip setiap klip (yang sudah diedit), dipotong sama seperti
subtitle render, lalu digeser sesuai durasi kumulatif klip ternormalisasi.
`&`, `<`, `>` di-escape dan baris baru dirapatkan, jadi teks tidak bisa
membentuk baris waktu (`-->`). Klip tanpa transkrip selesai dilewati.

`204` bila tidak ada teks sama sekali. Status error sama dengan
`/preview` (400 / 404 / 409).

### `DELETE /api/projects/{id}`
Menghapus proyek beserta semua klip, output, dan file-nya. Antrean penilaian
AI dipindai ulang, jadi pasangan klip proyek ini yang masih antre dibuang
tanpa memanggil AI. Giliran Asisten AI yang masih berjalan di proyek ini
dihentikan lebih dulu (ditunggu paling lama 5 detik), lalu riwayat
percakapannya ikut terhapus. Selama penghapusan, pesan baru, jawaban usulan,
dan percakapan baru di proyek itu ditolak `404`. Bila penghapusan gagal,
giliran yang sempat dihentikan tetap berstatus `dibatalkan`. `204`

### `POST /api/projects/{id}/clips?segment=hook`
Multipart form, field `files` (boleh lebih dari satu file). Setiap file menjadi
satu klip berstatus `queued`, lalu diproses worker di latar belakang.

File yang isinya sama persis (byte per byte) dengan klip lain di proyek yang
sama tidak disimpan. Pengecekannya per file, jadi file lain dalam upload yang
sama tetap disimpan:

`201` → `{ "clips": [Clip, ...], "skipped": [Skipped, ...] }`

```json
{
  "name": "hook-senyum (1).mp4",
  "reason": "File \"hook-senyum (1).mp4\" sama persis dengan klip H1 (hook-senyum.mp4). Kalau memang ingin mengupload ulang, hapus H1 dulu.",
  "duplicate_of": 7
}
```

Bila semua file dilewati: `409` → `{ "error": "...", "skipped": [Skipped, ...] }`.

Proyek lain boleh memakai file yang sama.

`507` bila sisa disk dikurangi ukuran upload kurang dari `RANGKAI_MIN_FREE_MB`.
Server bisa menolak sebelum file selesai terkirim, jadi UI memeriksa
`/api/health` lebih dulu supaya file besar tidak sia-sia dikirim.

### `DELETE /api/clips/{id}`
Menghapus klip, file-nya (termasuk salinan bersubtitle dan kartu visual), dan semua output
yang memakai klip itu. Tanda duplikat di proyek dihitung ulang. Antrean
penilaian AI dipindai ulang, jadi pasangan yang memakai klip ini dan masih
antre dibuang tanpa memanggil AI. `204`

### `PUT /api/clips/{id}/transcript`
Mengganti teks transkrip, misalnya membetulkan nama produk yang salah dengar.
Waktu setiap segmen tetap.

Body: `{ "segments": [{ "text": "Kulitku kusam banget dulu" }, { "text": "" }] }`

- Jumlah segmen harus sama dengan `transcript_segments` klip, urutannya juga.
- Teks yang dikosongkan membuang segmen itu dari subtitle.
- Spasi berlebih dirapikan; maksimal 500 karakter per segmen.

Output bersubtitle yang memakai klip ini dirender ulang, termasuk yang gagal.

`200` → Clip. `400` bila jumlah segmen tidak sama; `409` bila transkripnya
belum `done`.

### `POST /api/clips/{id}/transcript/retry`
Membuat ulang transkrip klip (`failed`, atau `done` yang ingin diulang).
Hasil edit sebelumnya diganti begitu transkrip baru selesai.

`200` → Clip berstatus `queued`. `400` bila STT tidak aktif; `409` bila klip
belum siap, tidak punya audio, atau transkripnya masih dibuat.

### `POST /api/clips/{id}/not-duplicate`
Menandai klip "bukan duplikat": `duplicate_of` dikosongkan dan klip ini tidak
akan ditandai lagi. Klip ini tetap bisa menjadi acuan untuk klip yang
diupload sesudahnya.

`200` → Clip

### `GET /api/clips/{id}/card`
Kartu visual klip: satu JPEG 2×2 berisi empat cuplikan gambar klip hasil
normalisasi. Dibuat otomatis setelah klip siap (lihat `has_card`).

`200` → `image/jpeg` dengan `Cache-Control: no-cache` (browser memeriksa ulang
lewat `If-Modified-Since`, dijawab `304` bila kartunya tidak berubah).

`404` → `Klip tidak ditemukan.`, atau `Kartu visual klip ini belum tersedia.`
bila kartunya belum dibuat, gagal dibuat, atau file-nya hilang. Menghapus
klip ikut menghapus kartunya.

### `POST /api/projects/{id}/render`
Body opsional: `{ "subtitles": true, "combo_keys": ["7-9-11", "8-9-11"] }`.

- `subtitles`: default `false`.
- `combo_keys`: kombinasi yang dirender, diambil dari `ai_combos[].key`.
  Tidak dikirim atau `null` → semua kombinasi. Array kosong **tidak** berarti
  semua: ditolak `400`. Maksimal 5000 key; key ganda dihitung sekali.

**Urutan antrian.** Output diantrikan sesuai urutan `combo_keys` (UI
mengirim kombinasi yang dicentang dalam urutan saran). Tanpa `combo_keys`:
urutan saran AI bila penilaian AI aktif, selain itu urutan Hook → Body →
CTA. Render berikutnya masuk antrian setelah output yang sudah antre. Render
juga menandai proyek tersusun (`arranged_at`), sama dengan
[Susun kombinasi](#post-apiprojectsidarrange).

Membuat output untuk setiap kombinasi terpilih dari klip berstatus `ready`:

- Tiga segmen terisi → Hook × Body × CTA
- Dua segmen terisi → kombinasi dua segmen sesuai urutan Hook → Body → CTA

Kombinasi yang sudah pernah dibuat tidak dibuat ulang; yang `failed` diantrikan
lagi, begitu juga yang pilihan `subtitles`-nya berbeda dari render sebelumnya.
Output kombinasi yang masih berlaku tetapi tidak dipilih tidak disentuh
(status, file, dan `pick`-nya tetap). Render tidak pernah mengubah `pick`.

**Output usang** (`stale`, kombinasinya tidak berlaku lagi) dihapus beserta
file-nya, **kecuali** yang `pick`-nya `keep`: output itu dipertahankan,
tetap `stale: true`, dan tetap masuk ZIP `?pick=keep`. Untuk membuangnya,
ubah pilihannya lalu Render lagi, atau hapus kliknya.

Dengan `subtitles`, klip yang belum punya transkrip ikut diantrikan
transkripnya, dan outputnya menunggu sampai transkrip semua kliknya selesai.
Klip tanpa audio dipakai apa adanya.

`202` →

```json
{
  "total": 2,
  "combos": 18,
  "queued": 2,
  "ai_pending": 1,
  "ai_pending_total": 7,
  "removed": 0,
  "kept_stale": 0
}
```

- `total`: jumlah kombinasi yang dirender (semua bila tanpa `combo_keys`).
- `combos`: jumlah semua kombinasi proyek.
- `queued`: output yang baru diantrikan.
- `ai_pending`: jumlah penilaian AI (pasangan + urutan lanjutan) yang masih
  dibutuhkan kombinasi **terpilih** (lihat [Penilaian AI](#penilaian-ai)); 0
  bila penilaian AI mati atau semuanya sudah dinilai. Pasangan atau slot yang
  klip / transkripnya belum siap belum dihitung; itu dinilai otomatis begitu
  siap.
- `ai_pending_total`: sama, untuk semua kombinasi proyek. Sama dengan
  `ai_pending` bila `combo_keys` tidak dikirim.
- `removed`: output usang yang dihapus.
- `kept_stale`: output usang yang dipertahankan karena `pick: "keep"`.

Bila penilaian AI aktif, Render juga menghapus hasil penilaian pasangan dan
urutan yang gagal di proyek ini (termasuk yang gagal karena timeout atau
error 5xx berulang) supaya dicoba lagi. Render tidak pernah menunggu atau
ditolak karena penilaian AI.

`400` bila `subtitles` diminta tetapi STT tidak aktif, bila `combo_keys`
kosong (`Pilih minimal satu kombinasi.`), atau lebih dari 5000
(`Terlalu banyak kombinasi dipilih (maksimal 5000).`).

`409` bila masih ada klip yang belum selesai diproses, ada klip yang gagal,
ada klip yang ditandai duplikat, kurang dari dua segmen yang terisi,
(dengan `subtitles`) ada klip yang transkripnya gagal, atau ada key di
`combo_keys` yang tidak berlaku lagi karena klip berubah
(`Sebagian kombinasi yang dipilih sudah tidak berlaku karena klip berubah. Muat ulang daftar lalu pilih lagi.`;
key yang dikirim tidak pernah disebut di pesan). Pada semua penolakan ini
tidak ada output yang dibuat atau dihapus.

Output baru dirender setelah semua kliknya `ready`. Bila salah satu kliknya
gagal diproses, output yang masih antri ikut `failed`. Begitu juga output
bersubtitle bila transkrip salah satu kliknya gagal; output itu dirender ulang
otomatis begitu transkripnya berhasil diulang.

### `POST /api/projects/{id}/picks`
Mengubah pilihan beberapa video sekaligus.

Body: `{ "output_ids": [12, 13, 14], "pick": "keep" }`

- `pick`: `keep` (Simpan) | `drop` (Buang) | `none` (kembali ke Belum dipilih)
- `output_ids`: 1–5000 id. Id milik proyek lain atau yang tidak ada diabaikan.

`200` → `{ "updated": 3 }`, yaitu jumlah output yang pilihannya **berubah**.
`updated_at` output tidak ikut berubah.

| Status | Pesan |
|---|---|
| 400 | `ID tidak valid.` |
| 400 | `Body JSON tidak valid: …` / `Body JSON hanya boleh berisi satu objek.` |
| 400 | `Pilihan tidak dikenal. Gunakan keep, drop, atau none.` |
| 400 | `Pilih minimal satu video.` |
| 400 | `Terlalu banyak video sekaligus (maksimal 5000).` |
| 404 | `Proyek tidak ditemukan.` |
| 500 | `Terjadi kesalahan di server.` |

### `GET /api/outputs/{id}/file`
Video hasil (`video/mp4`, mendukung Range untuk preview). Tambahkan
`?download=1` untuk mengunduh sebagai attachment
(`filename=<nama-proyek>_<label>.mp4`).

`409` bila output belum `done`; `404` bila file-nya hilang dari disk.

### `GET /api/projects/{id}/download.zip`
ZIP berisi semua output berstatus `done` (apa pun pilihannya), dengan nama
`<nama-proyek>.zip`. `409` bila belum ada.

Tambahkan `?pick=keep` untuk ZIP pilihan: hanya output `done` dengan
`pick` = `keep`, dengan nama `<nama-proyek>-pilihan.zip`.

| Status | Pesan |
|---|---|
| 400 | `Parameter pick hanya boleh berisi keep.` (nilai `pick` selain kosong atau `keep`) |
| 404 | `Proyek tidak ditemukan.` |
| 409 | `Belum ada video yang selesai dirender.` (tanpa `pick`) |
| 409 | `Belum ada video Disimpan yang selesai dirender.` (dengan `?pick=keep`) |

## Asisten AI

Asisten AI adalah panel obrolan per proyek. Model membaca data proyek lewat
alat baca (klip, transkrip, penilaian sambungan, kombinasi, video), lalu
**mengusulkan** aksi (potong klip, buang tepi hitam/beku, atur volume, edit
atau ulangi transkrip, susun atau render kombinasi, tandai video). Usulan
tidak pernah dijalankan sebelum pengguna menekan **Jalankan**.

Asisten aktif bila `RANGKAI_AI_BASE_URL` dan `RANGKAI_LLM_MODEL` diisi
(`assistant_enabled` di [`GET /api/health`](#get-apihealth)). Saat tidak
aktif, `state` tetap bisa dibaca (riwayat lama tetap tampil), sedangkan
semua `POST` dan `stream` menjawab `503`.

Semua rute di bawah memeriksa proyek lebih dulu (`404` →
`Proyek tidak ditemukan.`). Giliran dan usulan milik proyek lain dijawab
`404` dengan pesan yang sama seperti id yang tidak ada. `POST` ikut
proteksi lintas origin, dan semua rute (termasuk stream) melewati
pemeriksaan Host (lihat bagian atas).

### Objek

**Giliran** (`AgentRun`), satu putaran kerja asisten untuk satu pesan:

```json
{
  "id": 41,
  "conversation_id": 3,
  "project_id": 1,
  "status": "berjalan",
  "error": "",
  "steps": 3,
  "rounds": 2,
  "images": 0,
  "active_ms": 6120,
  "started_at": "...",
  "finished_at": null
}
```

- `status`: `berjalan` → `menunggu` (ada usulan yang menunggu jawaban) →
  `berjalan` lagi setelah semua usulan dijawab → `selesai` | `gagal` |
  `dibatalkan`.
- `error`: alasan singkat bila `gagal` (tanpa detail teknis).
- Di event dan `State`, giliran dikirim tanpa `conversation_id`,
  `project_id`, dan `images`.

**Usulan** (`EffectView`):

```json
{
  "id": 9,
  "run_id": 41,
  "tool": "buang_tepi_visual",
  "judul": "Buang 0,52 dtk awal hitam C2",
  "rincian": "...",
  "peringatan": ["Video yang memakai C2 akan dirender ulang."],
  "status": "diusulkan",
  "hasil": "",
  "dibuat": "...",
  "diputuskan": null,
  "selesai": null
}
```

- `status`: `diusulkan` → `disetujui` → `dijalankan` → `selesai` | `gagal`;
  atau `ditolak` (pengguna menekan Batal) / `dibatalkan` (giliran dihentikan
  atau diganti pesan baru). `tidak_pasti` berarti server berhenti saat aksi
  sedang dijalankan; periksa hasilnya di halaman proyek.
- `peringatan` selalu array (boleh kosong). Argumen mentah aksi tidak pernah
  dikirim.

**Event** (`AgentEvent`). Setiap perubahan dicatat sebagai event bernomor
`seq` yang naik per proyek:

```json
{ "seq": 412, "run_id": 41, "type": "aktivitas", "payload": { ... }, "created_at": "..." }
```

| `type` | `payload` |
|---|---|
| `percakapan` | `{ "conversation_id": 4 }`: percakapan baru dimulai (`run_id` null) |
| `pesan` | `{ "message_id": 201, "run_id": 41, "teks": "..." }`: pesan pengguna |
| `run` | `{ "run": Giliran, "fase": "berpikir" \| "alat" \| "menunggu" \| "antre" \| "" }` |
| `aktivitas` | `{ "step_id": "call_1", "tool": "...", "label": "...", "status": "berjalan" \| "selesai" \| "gagal" \| "menunggu_persetujuan", "args": {...}, "ringkasan": "...", "ms": 840 }` |
| `narasi` | `{ "message_id": 202, "teks": "..." }`: penjelasan di tengah giliran |
| `usulan` | `{ "effect": Usulan }`: usulan baru atau status usulan berubah |
| `jawaban` | `{ "message_id": 205, "teks": "..." }`: jawaban akhir giliran |
| `segarkan` | `{}`: data proyek berubah karena aksi; muat ulang `GET /api/projects/{id}` |

Event lama dipangkas otomatis (disimpan sekitar 2000 event terakhir per
proyek). Klien yang tertinggal terlalu jauh mendapat `reset` dan harus
memuat ulang `state`.

### `GET /api/projects/{id}/agent/state`
`200` → `State`, juga saat asisten tidak aktif.

```json
{
  "enabled": true,
  "alasan_mati": "",
  "conversation_id": 3,
  "last_seq": 412,
  "aktif": Giliran,
  "lebih_lama": false,
  "giliran": [
    {
      "run": Giliran,
      "pesan": { "id": 201, "teks": "Kenapa C2 diawali hitam?", "dibuat": "..." },
      "langkah": [
        { "jenis": "narasi", "message_id": 202, "teks": "Saya ukur dulu tepi C2.", "ringkasan": "", "ms": 0 },
        { "jenis": "alat", "step_id": "call_1", "tool": "periksa_tepi_klip", "label": "...",
          "status": "selesai", "args": { "klip": "C2" }, "ringkasan": "...", "ms": 840 }
      ],
      "usulan": [Usulan],
      "jawaban": null
    }
  ]
}
```

- `alasan_mati`: alasan asisten tidak aktif; `""` bila aktif.
- `aktif`: giliran yang masih `berjalan` atau `menunggu`, atau `null`.
- `giliran`: giliran percakapan aktif, lama ke baru. `?giliran=N` (1–50,
  default 20) membatasi jumlahnya; `lebih_lama: true` bila masih ada giliran
  yang lebih tua.
- `langkah`: urutan yang sama dengan event live, jadi UI cukup menambah
  event baru di akhir. Status langkah alat: `berjalan`, `selesai`, `gagal`,
  `menunggu_persetujuan`, atau `terputus` (giliran berakhir sebelum alatnya
  selesai).
- `last_seq`: seq event terakhir yang sudah tercakup di `State`. Buka stream
  dengan `?after=last_seq` supaya tidak ada event yang terlewat atau terulang.

**Polling cadangan.** `?after=S` mengembalikan event setelah `S` (maksimal
500), bentuknya sama dengan event SSE:

```json
{ "events": [AgentEvent, ...], "last_seq": 415, "reset": false }
```

`events` selalu array. `reset: true` (dengan `events` kosong) bila event
setelah `S` sudah dipangkas; muat ulang `state` tanpa `after`. Dipakai UI
hanya bila stream gagal tiga kali berturut-turut (mis. proxy mem-buffer
respons).

| Status | Pesan |
|---|---|
| 400 | `Parameter giliran harus angka 1 sampai 50.` |
| 400 | `Parameter after harus bilangan bulat 0 atau lebih.` |
| 404 | `Proyek tidak ditemukan.` |

### `GET /api/projects/{id}/agent/stream`
Server-Sent Events (`text/event-stream; charset=utf-8`). Setiap event:

```
id: 412
event: aktivitas
data: {"seq":412,"run_id":41,"type":"aktivitas","payload":{...},"created_at":"..."}

```

- **Titik mulai:** header `Last-Event-ID` (dikirim otomatis oleh
  `EventSource` saat menyambung ulang), lalu `?after=S`. Tanpa keduanya,
  stream mulai dari event terbaru; jadi muat `state` dulu lalu buka stream
  dengan `?after=last_seq`.
- **Ping:** `event: ping` dengan `data: {}` setiap 15 detik, tanpa `id`
  (tidak mengubah `Last-Event-ID`). Dipakai klien untuk mendeteksi koneksi
  mati dan menjaga koneksi dari batas idle proxy.
- **Reset:** bila event setelah titik mulai sudah dipangkas, server
  mengirim `event: reset` dengan `data: {}` lalu menutup stream. Klien
  memuat ulang `state` lalu menyambung lagi.
- Stream ditutup server setelah 30 menit (klien menyambung ulang dengan
  `Last-Event-ID`) dan saat server berhenti.
- Header `Cache-Control: no-cache, no-transform` dan `X-Accel-Buffering: no`
  supaya proxy tidak menahan event. Bila proxy tetap mem-buffer, UI pindah
  ke polling `state?after=`.
- Maksimal 4 stream per proyek dan 32 untuk seluruh server.

| Status | Pesan |
|---|---|
| 400 | `Last-Event-ID tidak valid.` / `Parameter after harus bilangan bulat 0 atau lebih.` |
| 404 | `Proyek tidak ditemukan.` |
| 429 | `Terlalu banyak tab membuka asisten. Tutup salah satu tab.` |
| 503 | `Asisten AI tidak aktif di server ini.` |

### `POST /api/projects/{id}/agent/messages`
Mengirim pesan dan memulai giliran baru.

Body: `{ "teks": "Kenapa C2 diawali hitam?", "replace_pending": false }`

- `teks`: 1–4000 karakter setelah spasi di awal/akhir dibuang.
- `replace_pending` (opsional): bila ada usulan yang menunggu jawaban,
  `true` membatalkan usulan itu (dan giliran lamanya) lalu memulai giliran
  baru. Tanpa itu → `409` dengan `kode`.

`202` → `{ "run": Giliran, "message_id": 201, "last_seq": 398 }`. Proses
selanjutnya (langkah, usulan, jawaban) datang lewat stream.

| Status | Pesan |
|---|---|
| 400 | `Tulis pesan dulu.` / `Pesan terlalu panjang (maksimal 4000 karakter).` |
| 400 | `Body JSON tidak valid: …` (termasuk field yang tidak dikenal) |
| 404 | `Proyek tidak ditemukan.` |
| 409 | `Asisten masih bekerja di proyek ini. Tunggu sampai selesai atau tekan Hentikan.` |
| 409 | `Ada usulan menunggu jawaban.`, body juga memuat `"kode": "usulan_menunggu"` |
| 429 | `Asisten sedang bekerja di proyek lain. Coba lagi sebentar lagi.` |
| 503 | `Asisten AI tidak aktif di server ini.` |

Body `409` usulan menunggu:

```json
{ "error": "Ada usulan menunggu jawaban.", "kode": "usulan_menunggu" }
```

### `POST /api/projects/{id}/agent/conversations`
Mengarsipkan percakapan aktif dan memulai yang baru. Body kosong atau `{}`.
Usulan yang masih menunggu ikut dibatalkan.

`201` → `{ "conversation_id": 4 }`

| Status | Pesan |
|---|---|
| 404 | `Proyek tidak ditemukan.` |
| 409 | `Hentikan asisten dulu sebelum memulai percakapan baru.` |
| 503 | `Asisten AI tidak aktif di server ini.` |

### `POST /api/projects/{pid}/agent/runs/{id}/cancel`
Menghentikan giliran (tombol **Hentikan**). Body kosong atau `{}`.

`200` → `{ "run": Giliran }`. Giliran yang `menunggu` langsung
`dibatalkan` beserta usulannya. Giliran yang `berjalan` dihentikan lalu
ditunggu paling lama 5 detik, jadi response biasanya sudah berstatus
`dibatalkan` (usulan yang belum selesai ikut `dibatalkan`). Hanya bila
langkah yang sedang jalan belum berhenti dalam 5 detik response masih
berstatus `berjalan`; status akhirnya datang lewat stream. Giliran yang
keburu selesai sendiri sebelum sempat dihentikan → `409`.

| Status | Pesan |
|---|---|
| 400 | `ID tidak valid.` |
| 404 | `Proyek tidak ditemukan.` / `Giliran asisten tidak ditemukan.` |
| 409 | `Asisten sudah selesai.` |
| 503 | `Asisten AI tidak aktif di server ini.` |

### `POST /api/projects/{pid}/agent/effects/{id}/answer`
Menjawab kartu usulan.

Body: `{ "keputusan": "jalankan" }` atau `{ "keputusan": "batal" }`

`200` → `{ "effect": Usulan }` dengan status `disetujui` atau `ditolak`.
Setelah semua usulan giliran itu dijawab, asisten melanjutkan giliran:
menjalankan yang disetujui, lalu melaporkan hasilnya lewat stream.

| Status | Pesan |
|---|---|
| 400 | `ID tidak valid.` / `Keputusan harus jalankan atau batal.` |
| 404 | `Proyek tidak ditemukan.` / `Usulan tidak ditemukan.` |
| 409 | `Usulan ini sudah dijawab.` |
| 409 | `Usulan ini sudah tidak berlaku.` (gilirannya sudah tidak menunggu) |
| 503 | `Asisten AI tidak aktif di server ini.` |

### Batas dan galat lain

- Paling banyak 2 giliran berjalan bersamaan di seluruh server (proyek lain
  → `429`), dan satu giliran per proyek.
- Error server lain → `500` `Gagal memproses permintaan asisten.` (detail
  hanya di log server). API key tidak pernah muncul di response, event,
  maupun log.

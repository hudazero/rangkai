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
| 403 | Permintaan yang mengubah data dikirim dari origin lain, atau header `Host` tidak diizinkan (lihat di bawah). Juga untuk video klip yang diminta dari situs lain |
| 404 | Proyek / klip / output / draf tidak ditemukan |
| 409 | Aksi belum bisa dilakukan pada kondisi sekarang (mis. klip masih diproses, revisi draf sudah berubah, atau ranking draf masih berjalan), atau file yang diupload sama persis dengan klip lain |
| 413 | Upload terlalu besar |
| 429 | Asisten AI sedang dipakai di terlalu banyak proyek, atau terlalu banyak tab membuka stream asisten (lihat [Asisten AI](#asisten-ai)) |
| 502 | Layanan AI gagal atau jawabannya tidak valid saat menilai [draf](#draf-virtual-timeline) |
| 503 | [Asisten AI](#asisten-ai) atau model AI untuk [draf](#draf-virtual-timeline) tidak aktif di server ini |
| 504 | Waktu penilaian [draf](#draf-virtual-timeline) habis |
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
  "arranged_at": "2026-12-14T09:05:00.000Z",
  "draft_ai_at": null
}
```

- `arranged_at`: waktu proyek pertama kali disusun (tombol "Susun
  kombinasi", lihat [`POST /api/projects/{id}/arrange`](#post-apiprojectsidarrange),
  atau Render pertama); `null` bila belum pernah.
- `draft_ai_at`: waktu fitur AI untuk [draf](#draf-virtual-timeline) pertama kali
  dipakai; `null` bila belum pernah. Setelah terisi, gambar klip dianalisis walau
  kombinasinya belum disusun.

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
  "media_revision": 1,
  "created_at": "..."
}
```

- `segment`: `hook` | `body` | `cta`
- `label`: huruf segmen + nomor urut (`H1`, `B2`, `C3`). Nomor tidak bergeser saat klip lain dihapus.
- `status`: `uploading` → `queued` → `processing` → `ready` | `failed`
- `error`: alasan gagal, termasuk pesan ffmpeg/ffprobe. Path folder data server
  dibuang, jadi yang tersisa hanya path relatif seperti `projects/1/uploads/4.mp4`.
- `duration_sec`: durasi klip hasil normalisasi, yaitu setelah jeda dipangkas.
- `media_revision`: naik bila klip dinormalisasi ulang dengan bagian file (awal
  atau durasi) yang berubah, atau dengan versi pemrosesan yang baru. Perubahan
  volume saja tidak menaikkannya; kenali lewat `edit_gain_db`. Pratinjau dan draf
  menyebut keduanya supaya tidak memakai media yang sudah diganti.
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
  `PUT /api/clips/{id}/transcript`. Hasil edit diganti bila transkrip diulang
  atau klip diproses ulang dengan bagian file yang berubah. Perubahan volume
  saja mempertahankannya.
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
output kombinasi yang memakainya, termasuk yang sedang dirender (`render_rev`
naik). Output hasil ekspor draf tidak ikut dirender ulang; perbarui drafnya lalu
ekspor lagi. Transkrip ikut diulang bila bagian file yang dipakai berubah; bila
hanya volume yang diubah, transkrip lama dipertahankan.

Klip atau output yang prosesnya terputus karena server mati dikembalikan ke
antrean saat server start; bila terputus 3 kali, statusnya menjadi `failed`. Klip
yang sudah `failed` tidak dicoba ulang oleh restart biasa: ubah potongannya, atau
hapus lalu upload ulang. Bila cara pemrosesan klip berubah di versi server yang baru,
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
- Output hasil ekspor [draf](#draf-virtual-timeline) memiliki ketiga ID klip
  bernilai `null`, `label` berupa `D<id draf>-v<revisi>` (ditambah `-T<kode>` bila
  bersubtitle), `ai` bernilai `null`, dan tidak pernah `stale`.
- `status`: `queued` → `rendering` → `done` | `failed`
- `subtitles`: transkrip setiap klip dibakar ke video. Output kombinasi
  bersubtitle menunggu sampai transkrip semua klipnya selesai, lalu otomatis
  dirender ulang setiap kali transkrip salah satu klipnya diedit atau diulang.
  Output draf memakai teks saat diekspor; ekspor lagi setelah transkrip berubah.
- `pick`: pilihanmu atas video ini: `none` (belum dipilih), `keep`
  (disimpan), atau `drop` (dibuang). Selalu ada; default `none`. Diubah lewat
  `POST /api/projects/{id}/picks`. Mengubah pilihan tidak mengubah
  `updated_at`, jadi video yang sedang diputar tidak dimuat ulang. Video yang
  dibuang tidak dihapus dan tetap masuk ZIP "Unduh semua".
- `render_rev`: naik bila output ini diantrikan ulang karena gagal lalu dirender
  lagi, pilihan `subtitles` berubah, transkrip klipnya berubah, atau potongan
  maupun volume klipnya diubah. Mulai dari 0 untuk output baru. UI memakainya
  untuk mengenali video yang dirender ulang (mis. setelah usulan Asisten AI
  dijalankan). Pengantrean ulang saat server start (render terputus atau versi
  pemrosesan klip baru) tidak menaikkannya; yang berubah hanya `updated_at`.
- `stale`: kombinasi video ini tidak berlaku lagi, karena ada segmen yang
  dulu kosong kini terisi (mis. CTA ditambahkan ke proyek dua segmen) atau
  sebaliknya. Yang dihitung adalah kombinasi dari **semua** klip proyek,
  termasuk yang masih diproses, gagal, atau ditandai duplikat, jadi klip yang
  diproses ulang tidak membuat output usang. Output usang dihapus saat Render
  berikutnya, kecuali yang `pick`-nya `keep` (lihat
  [Render](#post-apiprojectsidrender)).
- `ai`: penilaian AI atas sambungan antar klip di video ini, atau `null` bila
  penilaian AI mati, outputnya `stale`, atau salah satu klipnya gagal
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
Susunan bebas dengan beberapa Body atau potongan khusus disimpan sebagai draf dan
dinilai terpisah (lihat [Draf](#draf-virtual-timeline)). Bagian ini hanya
membahas kombinasi.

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
  tidak ada panggilan AI untuk pasangan yang klipnya sudah dihapus.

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
  "captions": { "7": [{ "start": 0.0, "end": 2.1, "text": "Kulitku kusam banget dulu" }] },
  "similar": [{ "a": 9, "b": 10, "basis": "ucapan" }],
  "drafts": [{ "draft_id": 42, "name": "Masalah dan solusi", "revision": 3 }],
  "draft_rank_limit": 16,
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
  "ai_vision": { "done": 5, "total": 6, "failed": 0, "off": false, "waiting": [13] },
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
    { "clip_id": 13, "label": "B3", "nilai": "tak_dinilai", "kutipan_a": "", "kutipan_b": "", "alasan": "Data visual salah satu klip belum tersedia.", "diturunkan": false, "konflik": false }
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
    { "media_revision": 1, "clip_id": 7, "label": "H1", "segment": "hook", "start": 0, "duration": 3.2 },
    { "media_revision": 1, "clip_id": 9, "label": "B1", "segment": "body", "start": 3.2, "duration": 8.5 },
    { "media_revision": 2, "clip_id": 11, "label": "C1", "segment": "cta", "start": 11.7, "duration": 4 }
  ],
  "cuts": [
    { "at": 3.2, "nilai": "kuat", "alasan": "Body langsung menjawab pertanyaan di akhir hook." },
    { "at": 11.7, "nilai": null, "alasan": null }
  ]
}
```

`queue_paused` dan `stt_enabled` sama dengan di `/api/health`, supaya UI bisa
menampilkan peringatan dan opsi subtitle tanpa memanggil endpoint lain.

- `captions`: baris subtitle setiap klip (kunci: ID klip) dari transkrip yang sudah
  diedit, dipotong sama seperti subtitle render. Klip tanpa teks tidak disertakan.
- `similar`: pasangan klip sebagian yang hampir sama. `basis` berisi `ucapan` atau
  `gambar`. Ini hanya petunjuk dan tidak memblokir render.
- `drafts`: daftar draf tanpa `segments`, terbaru dulu.
- `draft_rank_limit`: jumlah draf terbanyak untuk satu kali
  [ranking](#post-apiprojectsiddraftsrank); 0 bila model AI tidak aktif.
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
    `Menunggu transkrip H1.`, `Data visual salah satu klip belum tersedia.`, atau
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
    durasi klip ternormalisasi. Pemutar memakai `media_revision` untuk mengambil
    [video klip](#get-apiprojectsidclipsclipmedia). `null` bila ada klip yang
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
  punya output kombinasi. Output draf tidak dihitung. Selama `false`, penilaian AI belum berjalan untuk proyek ini:
  `ai_pairs` bernilai `{}`, `ai_slots` bernilai `[]`, setiap `ai` bernilai
  `null`, dan `ai_combos` memakai urutan Hook → Body → CTA.
- `ai_progress`: kemajuan penilaian AI kombinasi saran. `total` = jumlah
  pasangan (`ai_pairs`) + slot urutan lanjutan (`ai_slots`); `done` = yang
  tidak lagi `pending` (sudah dinilai, tidak bisa dinilai, atau gagal).
  Jika tersedia, `visual_clips` menghitung klip dengan analisis visual.
  `ai_progress` bernilai `null` bila AI mati atau proyek belum disusun.
- `ai_reviews` memetakan ID klip ke hasil analisis gambar klip itu. Nilainya
  `null` bila AI mati, atau proyek belum disusun dan belum memakai fitur AI draf;
  `{}` bila belum ada klip yang selesai dianalisis. Entri dapat memuat `produk`,
  `kreatif`, `gerak`, `sinkronisasi`, `visual_saja`, dan `potongan`. Saran
  potongan berlaku pada klip terkait dan belum diterapkan ke kombinasi.
- `ai_vision`: kemajuan analisis gambar klip, dengan syarat `null` yang sama.
  `waiting` memuat ID klip yang belum selesai, dan `off` bernilai `true` bila
  model tidak menerima gambar.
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
memulai render dan tidak membuat [draf](#draf-virtual-timeline).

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

### `GET /api/projects/{id}/clips/{clip}/media`
Video satu klip hasil normalisasi (`video/mp4`). Pemutar di UI memakai endpoint
ini untuk memutar kombinasi dan draf langsung di browser. Server tidak merakit
file gabungan dan tidak memanggil FFmpeg.

Parameter query:

- `rev` (wajib): `media_revision` klip.
- `gain` (opsional, default 0): `edit_gain_db` klip. Keduanya harus cocok dengan
  keadaan klip sekarang, jadi media yang sudah diganti tidak pernah tertukar.

Mendukung Range untuk menggeser posisi, dengan `Cache-Control: private, no-cache`,
`ETag` dari revisi klip, dan `Cross-Origin-Resource-Policy: same-origin`.

| Status | Pesan |
|---|---|
| 400 | `Revisi media tidak valid.` / `Volume sumber tidak valid.` |
| 403 | `Akses media ditolak.` (`Sec-Fetch-Site: cross-site` atau `same-site`) |
| 404 | `Media tidak tersedia.` |
| 409 | `Klip belum siap, sudah berubah, atau tidak tersedia di proyek ini.` |

Subtitle pratinjau disusun di browser dari `captions` pada
[GET proyek](#get-apiprojectsid).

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
kombinasi yang memakai klip itu. Output hasil ekspor draf tetap ada. Tanda duplikat di proyek dihitung ulang. Antrean
penilaian AI dipindai ulang, jadi pasangan yang memakai klip ini dan masih
antre dibuang tanpa memanggil AI. `204`

### `PUT /api/clips/{id}/transcript`
Mengganti teks transkrip, misalnya membetulkan nama produk yang salah dengar.
Waktu setiap segmen tetap.

Body: `{ "segments": [{ "text": "Kulitku kusam banget dulu" }, { "text": "" }] }`

- Jumlah segmen harus sama dengan `transcript_segments` klip, urutannya juga.
- Teks yang dikosongkan membuang segmen itu dari subtitle.
- Spasi berlebih dirapikan; maksimal 500 karakter per segmen.

Output kombinasi bersubtitle yang memakai klip ini dirender ulang, termasuk yang
gagal.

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
Body: `{ "subtitles": true, "combo_keys": ["7-9-11", "8-9-11"] }`.

- `subtitles`: default `false`.
- `combo_keys` (wajib): kombinasi yang dirender, diambil dari `ai_combos[].key`.
  Tidak dikirim, `null`, atau array kosong ditolak `400`; tidak ada nilai yang
  berarti "semua". Maksimal 5000 key; key ganda dihitung sekali.

**Urutan antrian.** Output diantrikan sesuai urutan `combo_keys` (UI
mengirim kombinasi yang dicentang dalam urutan saran). Render berikutnya masuk
antrian setelah output yang sudah antre. Render juga menandai proyek tersusun (`arranged_at`), sama dengan
[Susun kombinasi](#post-apiprojectsidarrange).

Membuat output untuk setiap kombinasi terpilih dari klip berstatus `ready`:

- Tiga segmen terisi → Hook × Body × CTA
- Dua segmen terisi → kombinasi dua segmen sesuai urutan Hook → Body → CTA

Kombinasi yang sudah pernah dibuat tidak dibuat ulang; yang `failed` diantrikan
lagi, begitu juga yang pilihan `subtitles`-nya berbeda dari render sebelumnya.
Output kombinasi yang masih berlaku tetapi tidak dipilih tidak disentuh
(status, file, dan `pick`-nya tetap), begitu juga output draf. Render tidak
pernah mengubah `pick`.

**Output usang** (`stale`, kombinasinya tidak berlaku lagi) dihapus beserta
file-nya, **kecuali** yang `pick`-nya `keep`: output itu dipertahankan,
tetap `stale: true`, dan tetap masuk ZIP `?pick=keep`. Untuk membuangnya,
ubah pilihannya lalu Render lagi, atau hapus klipnya.

Dengan `subtitles`, klip yang belum punya transkrip ikut diantrikan
transkripnya, dan outputnya menunggu sampai transkrip semua klipnya selesai.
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

- `total`: jumlah kombinasi yang dirender.
- `combos`: jumlah semua kombinasi proyek.
- `queued`: output yang baru diantrikan.
- `ai_pending`: jumlah penilaian AI (pasangan + urutan lanjutan) yang masih
  dibutuhkan kombinasi **terpilih** (lihat [Penilaian AI](#penilaian-ai)); 0
  bila penilaian AI mati atau semuanya sudah dinilai. Pasangan atau slot yang
  klip / transkripnya belum siap belum dihitung; itu dinilai otomatis begitu
  siap.
- `ai_pending_total`: sama, untuk semua kombinasi proyek.
- `removed`: output usang yang dihapus.
- `kept_stale`: output usang yang dipertahankan karena `pick: "keep"`.

Bila penilaian AI aktif, Render juga menghapus hasil penilaian pasangan dan
urutan yang gagal di proyek ini (termasuk yang gagal karena timeout atau
error 5xx berulang) supaya dicoba lagi. Render tidak pernah menunggu atau
ditolak karena penilaian AI.

`400` bila `subtitles` diminta tetapi STT tidak aktif, bila `combo_keys` kosong
atau tidak dikirim (`Pilih minimal satu kombinasi.`), atau lebih dari 5000
(`Terlalu banyak kombinasi dipilih (maksimal 5000).`).

`409` bila masih ada klip yang belum selesai diproses, ada klip yang gagal,
ada klip yang ditandai duplikat, kurang dari dua segmen yang terisi,
(dengan `subtitles`) ada klip yang transkripnya gagal, atau ada key di
`combo_keys` yang tidak berlaku lagi karena klip berubah
(`Sebagian kombinasi yang dipilih sudah tidak berlaku karena klip berubah. Muat ulang daftar lalu pilih lagi.`;
key yang dikirim tidak pernah disebut di pesan). Pada semua penolakan ini
tidak ada output yang dibuat atau dihapus.

Output baru dirender setelah semua klipnya `ready`. Bila salah satu klipnya
gagal diproses, output yang masih antri ikut `failed`. Begitu juga output
bersubtitle bila transkrip salah satu klipnya gagal; output itu dirender ulang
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

## Draf (Virtual Timeline)

Draf adalah daftar potongan klip berurutan yang tidak terikat pola satu klip per
bagian. Menyimpan, memutar, dan menilai draf tidak menormalisasi ulang klip dan
tidak mengantrekan render. Latar belakang rancangannya ada di
[Virtual Timeline](virtual-timeline.md).

### Objek Draft

```json
{
  "draft_id": 42,
  "name": "Masalah dan solusi",
  "revision": 3,
  "segments": [
    {
      "clip_id": 3,
      "media_revision": 1,
      "in_frame": 45,
      "out_frame": 135,
      "volume": 1,
      "camera": { "type": "zoom-in", "amount_pct": 8, "focus": "center" },
      "transition": { "type": "fade", "frames": 8 },
      "layers": [
        {
          "type": "video",
          "clip_id": 12,
          "media_revision": 1,
          "in_frame": 0,
          "out_frame": 45,
          "volume": 0,
          "start_frame": 15,
          "position": "top-right",
          "width_pct": 36
        },
        {
          "type": "text",
          "text": "Kulit kusam?",
          "style": "headline",
          "position": "top",
          "start_frame": 0,
          "duration_frames": 60
        }
      ]
    },
    { "clip_id": 7, "media_revision": 2, "in_frame": 60, "out_frame": 300, "volume": 0.9 }
  ]
}
```

- `name`: 1–100 karakter. `segments`: 1–32 potongan.
- `revision`: naik 1 setiap kali draf disimpan. Penyimpanan, penghapusan, ranking,
  dan ekspor menyebut revisi yang dimaksud, jadi perubahan lama tidak menimpa
  yang baru.
- `media_revision` dan `source_gain_db` (dihilangkan bila 0) harus sama dengan
  `media_revision` dan `edit_gain_db` klip saat ini.
- `in_frame` termasuk dalam potongan dan `out_frame` adalah frame pertama
  setelahnya: `0 ≤ in_frame < out_frame ≤ jumlah frame klip`. Frame dihitung dari
  nol pada klip hasil normalisasi memakai FPS proyek.
- `volume`: 0–1.
- `camera` (opsional): `type` berisi `zoom-in`, `zoom-out`, `pan-left`,
  `pan-right`, `pan-up`, atau `pan-down`; `amount_pct` 1–30. `focus` hanya untuk
  zoom: `center`, `left`, `right`, `top`, `bottom`, `top-left`, `top-right`,
  `bottom-left`, atau `bottom-right`.
- `transition` (opsional, bukan pada potongan terakhir): `type` berisi `fade` atau
  `dissolve`; `frames` minimal 2, paling banyak satu detik dan tidak lebih dari
  separuh potongan terpendek di sambungan itu. `dissolve` menumpuk kedua
  potongan, sehingga durasi draf berkurang sebanyak `frames`.
- `layers` (opsional): paling banyak 4 B-roll dan 4 teks per potongan, serta 32
  B-roll per draf. `start_frame` dihitung dari awal potongan. Lapisan sejenis
  tidak boleh bertumpuk, dan lapisan tidak boleh masuk ke bagian `dissolve`.
  - `video`: B-roll senyap (`volume` selalu 0). `position` kosong atau `full`
    memenuhi layar; `top-left`, `top-right`, `bottom-left`, dan `bottom-right`
    memakai `width_pct` 20–60.
  - `text`: paling panjang 60 karakter tanpa `{`, `}`, dan `\`. `style` berisi
    `headline`, `badge`, atau `cta`; `position` berisi `top`, `center`, atau
    `bottom`.

Klip yang dipakai harus berstatus `ready` dan tidak ditandai duplikat.

Error yang berlaku untuk endpoint draf:

| Status | Pesan |
|---|---|
| 400 | Penjelasan aturan yang dilanggar (susunan, lapisan, kamera, atau transisi) |
| 404 | `Proyek atau draf tidak ditemukan.` |
| 409 | `Draf sudah berubah atau dihapus. Buka ulang atau simpan sebagai salinan.` |
| 409 | `Klip belum siap, sudah berubah, atau tidak tersedia di proyek ini.` |

### `POST /api/projects/{id}/drafts`
Menyimpan draf baru. Body: objek Draft tanpa `draft_id` dan `revision` (atau
keduanya 0). `201` → Draft. `400` → `Draf baru belum memiliki ID.` bila `draft_id`
diisi, atau `Periksa nama draf, jumlah segmen, rentang frame, volume, dan posisi B-roll.`
bila hanya `revision` yang diisi.

### `GET /api/projects/{id}/drafts/{draft}`
`200` → Draft lengkap dengan `segments`.

### `PUT /api/projects/{id}/drafts/{draft}`
Mengganti isi draf. Body: objek Draft dengan `revision` yang sedang dibuka.
`200` → Draft dengan `revision` yang sudah naik. `400` → `ID draf tidak cocok.`
bila `draft_id` di body berbeda dengan alamatnya. `409` bila revisinya sudah
berubah.

### `DELETE /api/projects/{id}/drafts/{draft}?revision=N`
Menghapus draf pada revisi itu. Video yang sudah diekspor tetap ada. `204`.
`400` → `Revisi draf tidak valid.`

### `POST /api/projects/{id}/drafts/cuts`
Menyarankan titik potong di setiap sambungan dari jeda suara, transkrip, dan
gerakan gambar yang sudah tersimpan. Tidak memanggil AI dan tidak mengubah draf.
Body: objek Draft (boleh belum disimpan). `200` → array:

```json
[
  { "after": 1, "out_frame": 128, "in_frame": 64, "reason": "..." }
]
```

- `after`: sambungan setelah potongan ke-`after`, dihitung dari 1.
- `out_frame` berlaku untuk potongan sebelum sambungan dan `in_frame` untuk
  potongan sesudahnya.
- Yang dilewati: sambungan `dissolve`, dua potongan bersambung dari klip yang
  sama, dan sambungan yang titik potong terbaiknya hanya sedikit lebih baik
  daripada potongan sekarang. Array bisa kosong (`[]`).

### `POST /api/projects/{id}/drafts/analyze`
Menyiapkan bahan visual untuk fitur AI draf: menandai `draft_ai_at` proyek dan
mencoba lagi analisis gambar yang gagal. `200` → objek `ai_vision` (lihat
[GET proyek](#get-apiprojectsid)). `503` → `Model AI belum tersedia.`

### `POST /api/projects/{id}/drafts/rank`
Menilai 1–16 draf tersimpan dengan AI. Permintaan menunggu sampai penilaian
selesai, paling lama 3 menit, dan penilaian tetap berjalan walau koneksinya
ditutup. Satu proyek hanya menjalankan satu penilaian.

```json
{
  "drafts": [{ "draft_id": 42, "revision": 3 }, { "draft_id": 43, "revision": 1 }],
  "check_visual": true,
  "goal": "balanced"
}
```

- `goal`: `balanced` (default), `viral`, `sales`, `ugc`, `storytelling`, atau
  `showcase`.
- `check_visual`: kirim juga gambar di titik sambungan untuk paling banyak lima
  draf teratas. Bila model tidak menerima gambar, draf diberi peringatan.

`200` →

```json
{
  "running": false,
  "drafts": [{ "draft_id": 42, "revision": 3 }, { "draft_id": 43, "revision": 1 }],
  "check_visual": true,
  "goal": "balanced",
  "ranks": [
    {
      "draft_id": 42,
      "revision": 3,
      "joins": [{ "after": 1, "score": 72, "reason": "..." }],
      "join_count": 1,
      "visual_updated": true,
      "score": 74,
      "evidence": 90,
      "aspects": { "hook": 82, "cerita": 78, "visual": 72, "retensi": 80, "pesan": 85, "cta": 70, "potongan": 75 },
      "reason": "...",
      "review_segment": 1,
      "arc": {
        "summary": "...",
        "promise": "kulit kusam hilang",
        "body": "menepati",
        "cta": "nyambung"
      },
      "scores": { "balanced": 74, "viral": 75, "sales": 75, "ugc": 75, "storytelling": 74, "showcase": 73 },
      "confidence": "tinggi",
      "parts": [{ "clip_id": 3, "in": 1.5, "out": 4.5 }, { "clip_id": 7, "in": 2, "out": 10 }],
      "duration_sec": 11
    }
  ],
  "clip_ids": [3, 4, 7, 12],
  "goals": { "balanced": { "hook": 20, "cerita": 20 } },
  "variations": [{ "role": "hook", "draft_ids": [42, 43] }]
}
```

Angka di contoh hanya ilustrasi. Hasil sebenarnya memuat `ranks` untuk setiap draf
yang diminta, dan `goals` memuat bobot kedelapan aspek untuk semua tujuan.

- `ranks` sudah diurutkan untuk `goal`: draf tanpa konflik dulu, lalu yang
  buktinya cukup, lalu skor tertinggi.
- `score` adalah `scores[goal]`. `scores` memuat skor semua tujuan, jadi UI bisa
  berganti tujuan tanpa memanggil AI lagi.
- `aspects`: nilai 0–100 dari AI untuk aspek yang punya bukti.
- `evidence`: kelengkapan bukti, 0–100. Skor dasar dikalikan
  `(40 + 0,6 × evidence) / 100`. Di bawah 40, `provisional` bernilai `true`.
- `confidence`: `rendah`, `sedang`, atau `tinggi`.
- `arc`: alur cerita. `promise` adalah kutipan janji pembuka. `body` berisi
  `menepati`, `sebagian`, atau `meleset`; `cta` berisi `nyambung`, `lemah`, atau
  `lepas`. `issues` memuat paling banyak 3 masalah yang kutipannya ditemukan di
  draf, dan menurunkan aspek `cerita`.
- `conflicts`: produk atau fakta yang bertentangan menurut ucapan atau teks layar
  (`title`, `segment_a`, `quote_a`, `segment_b`, `quote_b`). Skor dasarnya
  dibatasi 50.
- `warnings`: hal yang perlu dicek, misalnya klip mirip atau bukti yang kurang.
- `variations`: kelompok draf yang hanya berbeda di satu bagian (`hook`, `body`,
  atau `cta`) untuk uji A/B.
- Nomor potongan pada `review_segment`, `joins[].after`, `segment`, dan
  `segment_a`/`segment_b` dihitung dari 1.

| Status | Pesan |
|---|---|
| 400 | `Pilih 1–16 draf tersimpan.` / `Tujuan konten tidak dikenal.` |
| 400 | `Bahan penilaian terlalu panjang. Pilih lebih sedikit draf atau pendekkan rentangnya.` |
| 409 | `Ranking draf proyek ini masih berjalan.` / `Penilaian dibatalkan.` |
| 409 | `Analisis visual klip pada draf ini masih berjalan. Nilai lagi setelah selesai.` |
| 409 | `Bahan draf berubah selama penilaian. Periksa lalu nilai ulang.` |
| 502 | `Jawaban AI belum valid. Ranking tidak diterapkan.` / `Layanan AI belum berhasil menilai draf. Coba lagi nanti.` |
| 503 | `Model AI belum tersedia.` |
| 504 | `Waktu penilaian habis. Coba lebih sedikit draf.` |

### `GET /api/projects/{id}/drafts/rank`
Hasil penilaian terakhir dengan bentuk yang sama, tanpa memanggil AI. `running`
bernilai `true` bila penilaian masih berjalan. `ranks`, `drafts`, `clip_ids`,
`goals`, dan `variations` bernilai `null` bila penilaian masih berjalan, belum
pernah ada penilaian, draf atau bahannya sudah berubah, atau hasil tersimpannya
sudah tidak ada. Pada hasil yang berhasil, termasuk dari `POST`, `variations` bisa
tetap `null` bila tidak ada kelompok draf untuk uji A/B.

### `DELETE /api/projects/{id}/drafts/rank`
Membatalkan penilaian yang sedang berjalan dan menunggu sampai berhenti. `204`

### `POST /api/projects/{id}/drafts/{draft}/render`
Mengantrekan ekspor satu revisi draf. Body: `{ "revision": 3, "subtitles": true }`.

`200` → `{ "label": "D42-v3-T1a2b3c4d5e6f", "queued": true }`. Tanpa subtitle,
labelnya `D42-v3`. `queued` bernilai `false` bila ekspor yang sama persis (revisi,
pilihan subtitle, dan isi subtitle) sudah selesai, sedang dirender, atau masih
antre. Pilihan subtitle lain atau transkrip yang sudah berubah membuat output
baru, dan ekspor yang gagal diantrikan ulang.

`400` → `Periksa revisi dan pengaturan subtitle.` bila revisinya tidak diisi atau
subtitle diminta saat STT tidak aktif. `409` →
`Transkrip belum siap. Tunggu transkrip selesai atau ekspor tanpa subtitle.`

Hasilnya muncul sebagai [Output](#output) biasa. Draf lain, klip, dan output
kombinasi tidak berubah.

## Asisten AI

Asisten AI adalah panel obrolan per proyek. Model membaca data proyek lewat
alat baca (klip, transkrip, penilaian sambungan, kombinasi, draf, video), lalu
**mengusulkan** aksi (potong klip, buang tepi hitam/beku, atur volume, edit
atau ulangi transkrip, susun satu draf, susun 2–3 alternatif draf, beri efek pada
salinan draf, susun atau render kombinasi, tandai video). Usulan tidak pernah
dijalankan sebelum pengguna menekan **Jalankan**. Menyetujui usulan draf hanya
menyimpan drafnya.

**Tinjauan mandiri.** Sebelum usulan susun draf atau alternatif draf tampil,
server memeriksa potongan di tengah ucapan, lalu meminta AI menilai alur cerita
dan gambar sambungannya. Bila ada temuan, usulan ditahan sekali dan asisten
diminta memperbaikinya. Temuan yang tersisa ditulis di `peringatan`; catatan bahwa
tinjauan AI tidak tersedia, dilewati, atau gambar sambungannya belum diperiksa
ditulis di akhir `rincian`. Usulan efek pada salinan draf tidak ditinjau.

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
| `aktivitas` | `{ "step_id": "call_1", "tool": "...", "label": "...", "status": "berjalan" \| "selesai" \| "gagal" \| "menunggu_persetujuan" \| "dibatalkan" \| "terputus", "args": {...}, "ringkasan": "...", "ms": 840 }` |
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
  `menunggu_persetujuan`, `dibatalkan` (usulannya ditolak atau dibatalkan), atau
  `terputus` (giliran berakhir sebelum alatnya selesai).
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

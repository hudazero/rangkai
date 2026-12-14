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
| 403 | Permintaan yang mengubah data dikirim dari origin lain (lihat di bawah) |
| 404 | Proyek / klip / output tidak ditemukan |
| 409 | Aksi belum bisa dilakukan pada kondisi sekarang (mis. klip masih diproses), atau file yang diupload sama persis dengan klip lain |
| 413 | Upload terlalu besar |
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
mengubah pilihan, atau menghapus proyek. UI Rangkai sendiri (origin yang
sama) dan semua `GET`/`HEAD` tidak terpengaruh. curl, skrip, atau klien lain
yang tidak mengirim header `Origin` maupun `Sec-Fetch-Site` tetap bisa
memanggil semua endpoint.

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
  "created_at": "2026-12-14T09:00:00.000Z"
}
```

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
  "ai": { "state": "unsure", "score": 55, "pairs": ["7-9", "9-11", "7-11"] },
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
- `ai`: penilaian AI atas sambungan antar klip di video ini, atau `null` bila
  penilaian AI mati (lihat [Penilaian AI](#penilaian-ai)).
  - `state`: `good` | `unsure` | `bad` | `pending` | `failed` | `unscored`
  - `score`: 0–100 untuk `good`/`unsure`/`bad`; `null` untuk state lain.
    Bila video sudah `bad` padahal sebagian pasangannya belum selesai
    dinilai, skornya dihitung dari pasangan yang sudah dinilai saja.
  - `pairs`: kunci pasangan klip di video ini, dalam urutan putar, lalu cek
    fakta H…C untuk video tiga segmen. Rinciannya ada di `ai_pairs` pada
    `GET /api/projects/{id}`.

### Penilaian AI

Penilaian AI aktif bila `RANGKAI_LLM_MODEL` **dan** `RANGKAI_STT_MODEL` diisi,
karena yang dinilai adalah transkrip ucapan.

Yang dinilai bukan video utuh, tetapi **pasangan klip**:

- **sambung**: dua klip yang diputar berurutan (H → B, B → C, atau dua segmen
  apa pun pada proyek dua segmen). Kuncinya `"<id klip pertama>-<id klip kedua>"`,
  labelnya mis. `H1 → B2`.
- **fakta**: hook dan CTA pada video tiga segmen, untuk mencari produk atau
  fakta yang bertentangan walau masing-masing nyambung dengan body. Labelnya
  mis. `H1 … C2`.

Satu pasangan dinilai sekali lalu dipakai semua video yang memuatnya, jadi
proyek 5×5×5 (125 video) cukup 75 penilaian. Hasilnya disimpan per isi teks
(tanpa id klip), sehingga juga dipakai ulang di proyek lain. Mengedit atau
mengulang transkrip membuat pasangan yang memakai klip itu dinilai ulang
otomatis; perubahan yang hanya menyangkut huruf besar, jumlah spasi, atau
tanda baca di antara kata tidak (aturannya sama dengan pencocokan kutipan di
bawah, jadi `e-commerce` → `ecommerce` tetap dianggap teks baru).

LLM tidak memberi skor. LLM hanya menyebut kode masalah beserta kutipan persis
dari transkrip. Server membuang kutipan yang tidak ada di transkrip, lalu
menghitung skor sendiri. Kutipan dicocokkan per kata utuh: huruf besar
diabaikan, tanda baca dan peralihan huruf–angka dianggap pemisah kata, dan
jumlah spasi tidak berpengaruh. Jadi `Rp99.000` dan `Rp 99.000` dianggap sama,
tetapi `Rp99000` dan `Rp99.000`, `skincare` dan `skin care`, atau `ecommerce`
dan `e-commerce` tidak, dan potongan kata seperti `ser` dari `serum` tidak
dianggap ada. Kutipan yang disimpan dan ditampilkan diambil dari potongan
transkrip asli yang cocok, bukan dari tulisan LLM, jadi ejaan dan tanda
bacanya sama dengan transkrip.

| Kode | Berlaku untuk | Bobot | Judul di alasan |
|---|---|---|---|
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
| `unscored` | Tidak dinilai | Salah satu klip tidak punya suara, tidak berisi ucapan, transkripnya gagal / belum ada, atau klipnya gagal diproses |

State video diambil dari pasangannya:

1. `bad` bila pasangan yang sudah dinilai saja sudah cukup untuk `bad` (ada
   kode berat, atau skor gabungannya di bawah 50), walau pasangan lain masih
   `pending`, `failed`, atau `unscored`. Video yang pasti tidak cocok langsung
   terlihat tanpa menunggu semua pasangannya.
2. Selain itu, prioritasnya `unscored` > `failed` > `pending` > hasil skor
   gabungan.

Penilaian berjalan di latar belakang, satu pasangan sekaligus, dan tidak
pernah menahan render.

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
  "llm_enabled": true
}
```

- `queue_paused`: alasan antrian dijeda (mis. disk hampir penuh), atau `""`
  bila berjalan normal. Antrian lanjut sendiri begitu ruang disk cukup lagi.
- `disk_free_mb`: sisa ruang disk di folder data; tidak ada bila gagal dibaca.
- `min_free_mb`: batas `RANGKAI_MIN_FREE_MB`; 0 berarti pengecekan disk mati.
- `stt_enabled`: transkrip dan subtitle tersedia (`RANGKAI_STT_MODEL` diisi).
- `llm_enabled`: model chat untuk fitur AI tersedia (`RANGKAI_LLM_MODEL` diisi).
  Penilaian AI baru aktif bila `stt_enabled` juga `true`, karena yang dinilai
  adalah transkrip; lihat `ai_scoring` di `GET /api/projects/{id}`.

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
  }
}
```

`queue_paused` dan `stt_enabled` sama dengan di `/api/health`, supaya UI bisa
menampilkan peringatan dan opsi subtitle tanpa memanggil endpoint lain.

- `ai_scoring`: penilaian AI aktif (`RANGKAI_LLM_MODEL` dan `RANGKAI_STT_MODEL`
  diisi). Bila `false`, `ai_pairs` bernilai `{}` dan setiap `outputs[].ai`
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

UI memanggil ini berulang (polling): tiap 1,5 detik selama ada klip atau
output yang masih diproses, dan tiap 5 detik selain itu. Hasil penilaian AI
muncul lewat polling yang sama.

### `DELETE /api/projects/{id}`
Menghapus proyek beserta semua klip, output, dan file-nya. Antrean penilaian
AI dipindai ulang, jadi pasangan klip proyek ini yang masih antre dibuang
tanpa memanggil AI. `204`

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
Menghapus klip, file-nya (termasuk salinan bersubtitle), dan semua output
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

### `POST /api/projects/{id}/render`
Body opsional: `{ "subtitles": true }` (default `false`).

Membuat output untuk setiap kombinasi dari klip berstatus `ready`:

- Tiga segmen terisi → Hook × Body × CTA
- Dua segmen terisi → kombinasi dua segmen sesuai urutan Hook → Body → CTA

Kombinasi yang sudah pernah dibuat tidak dibuat ulang; yang `failed` diantrikan
lagi, begitu juga yang pilihan `subtitles`-nya berbeda dari render sebelumnya.

Dengan `subtitles`, klip yang belum punya transkrip ikut diantrikan
transkripnya, dan outputnya menunggu sampai transkrip semua kliknya selesai.
Klip tanpa audio dipakai apa adanya.

`202` → `{ "total": 27, "queued": 27, "ai_pending": 45 }`

- `ai_pending`: jumlah pasangan klip yang akan dinilai AI (lihat
  [Penilaian AI](#penilaian-ai)); 0 bila penilaian AI mati atau semua
  pasangannya sudah dinilai. Pasangan yang klip atau transkripnya belum siap
  belum dihitung; pasangan itu dinilai otomatis begitu siap.

Bila penilaian AI aktif, Render juga menghapus hasil penilaian yang gagal di
proyek ini (termasuk yang gagal karena timeout atau error 5xx berulang)
supaya dicoba lagi. Render tidak pernah menunggu atau ditolak karena
penilaian AI.

`400` bila `subtitles` diminta tetapi STT tidak aktif.

`409` bila masih ada klip yang belum selesai diproses, ada klip yang gagal,
ada klip yang ditandai duplikat, kurang dari dua segmen yang terisi, atau
(dengan `subtitles`) ada klip yang transkripnya gagal.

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

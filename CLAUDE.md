# Panduan agent untuk Rangkai

Rangkai menyusun klip iklan dari bagian Hook (H), Body (B), dan CTA (C).
Pengguna meninjau kombinasi dan memilih video yang akan dirender.

**Upload → Normalisasi → Susun kombinasi → Penilaian AI jika aktif → Preview → Pilih video → Render pilihan**

## Sebelum mengubah kode

1. Cek MCP Obsidian terlebih dahulu. Jika ada vault Rangkai, baca konteks dan
   keputusan yang relevan. Jika tidak ada, lanjutkan dari repo tanpa membuat vault.
2. Cek `git status --short`. Pertahankan perubahan pengguna, termasuk file baru
   yang belum dilacak Git. Batasi perubahan pada tugas yang diminta.
3. Telusuri input, validasi, pemrosesan, penyimpanan, dan hasil sampai ke pemakai
   fitur. Periksa juga jalur kegagalan, pembatalan, dan pekerjaan di latar belakang.
4. Utamakan kode aktual jika berbeda dengan catatan atau dokumentasi.
   Draf, skor berbobot, dan ranking di [Virtual Timeline](docs/virtual-timeline.md)
   dan [ranking AI](docs/ranking.md) sudah berjalan. Proxy, WebCodecs, dan Canvas
   masih rencana. Jika angka atau batas di dokumen berbeda, ikuti kode.

## Peta kode

| Area | Mulai dari | Tanggung jawab |
| --- | --- | --- |
| Startup | `cmd/server/main.go`, `internal/config` | Konfigurasi `RANGKAI_*`, FFmpeg, FFprobe, pemulihan antrean, dan dependensi layanan |
| HTTP | `internal/api/server.go`, `internal/api/projects.go` | Rute, validasi, respons, dan status proyek |
| UI | `web/static/js/main.js`, `web/static/js/pages`, `web/static/css`, `web/web.go` | Modul JavaScript tanpa framework, DOM, polling, dan aset yang disematkan ke binary Go |
| Data | `internal/store`, `internal/storage` | SQLite melalui `database/sql`, transaksi, migrasi, dan lokasi file proyek |
| Pemrosesan | `internal/worker`, `internal/media`, `internal/subtitle` | Antrean, normalisasi, analisis media, subtitle, preview, dan render |
| Kombinasi | `internal/combo`, `internal/score` | Pembentukan kombinasi, validasi bukti, skor, dan urutan rekomendasi |
| Draf | `internal/api/drafts.go`, `internal/store/drafts.go`, `internal/timeline`, `internal/media/timeline.go`, `internal/score/drafts.go`, `internal/agent/drafts.go`, `web/static/js/pages/project/drafts` | Segmen dan revisi draf, efek, pemutar, titik potong, ranking, dan ekspor |
| AI | `internal/ai`, `internal/agent` | Klien model, transkripsi, analisis visual, percakapan, dan persetujuan aksi |

## Preview, pilihan, dan render

Untuk draf, simpan potongan per draf tanpa memanggil `SetClipEdit`. Preview draf
dan ekspor harus memakai revisi yang sama. Konflik produk atau fakta diturunkan
dari temuan alur cerita (`DraftArc`), jadi jangan menambah sumber konflik lain.
Pertahankan aturan berikut untuk kombinasi klasik.

- Gunakan `score.Combos(clips, score.Planned)` untuk saran. Minimal dua bagian
  harus terisi. Klip gagal dan duplikat dikecualikan. Pemeriksaan apakah output
  lama masih berlaku memakai `score.Combos(clips, nil)`. Pertahankan perbedaan ini.
- **Susun kombinasi** dan **Preview** tidak boleh mengantrekan render final
  atau mencentang video otomatis. Preview tidak memakai FFmpeg: browser memutar
  klip hasil normalisasi berurutan lewat `GET /api/projects/{id}/clips/{clip}/media`
  (`handleDraftMedia` di `internal/api/drafts.go`), dan subtitle diambil dari `captions`.
- Di `web/static/js/pages/project/player.js` dan `playback.js`, pertahankan posisi
  pemutar saat polling. Gunakan kunci kombinasi dan `segSig` di `combos.js` untuk
  membatalkan pilihan saat segmen berubah.
- **Render pilihan** harus mengirim `combo_keys` berisi kunci yang dipilih.
  Di API, field yang hilang, bernilai `null`, atau berupa array kosong ditolak
  dengan `400`. Jangan kirim permintaan jika tidak ada pilihan.
- Tombol render (`handleRender`) dan Asisten (lewat `RenderService.RenderCombos`)
  berbagi fungsi inti `RenderService.render` di `internal/api/render.go`.
  Pertahankan validasi, penguncian per proyek, dan pemeriksaan ulang sebelum
  menulis antrean di fungsi itu.
- **Coba potongan** hanya memutar rentang waktu. Setelah pengguna menyetujui
  edit, `SetClipEdit` mengubah klip bersama dan dapat mengantrekan ulang output
  yang memakainya. Tampilkan dampak pada transkrip dan video lama sebelum persetujuan.

## AI, biaya, dan ranking

- Transkripsi dan model bahasa dikonfigurasi terpisah. Jika transkrip tidak
  tersedia, sambungan masih bisa dinilai dari bukti visual kedua klip.
  Jangan menyimpulkan fakta ucapan dari gambar.
- Gunakan `score.Build` di `internal/score/build.go` untuk worker, API, dan
  Asisten. Urutan di `SortCombos` mengikuti status, kecocokan sambungan, skor
  setelah penalti, skor kreatif, lalu urutan asli. Jaga tampilan UI tetap selaras.
- Gunakan kembali analisis klip di `internal/worker/vision.go`. Cocokkan
  `MediaRevision` dan `ai.VisionVersion` sebelum memakai hasil tersimpan.
  Perubahan transkrip saja tidak memerlukan pengiriman ulang gambar seluruh klip.
- Ranking awal memakai teks dan metadata yang tersedia. Pemeriksaan gambar
  sambungan langsung dibatasi pada maksimal dua kandidat teratas per klip asal
  dengan nilai kuat atau cukup. Hindari panggilan model saat polling atau preview.
- Saat mengubah prompt atau format hasil, periksa versi cache terkait, kunci
  input, serta validator `score.CheckPair` dan `score.CheckSlot`. Perubahan
  versi dapat memicu analisis ulang berbayar pada proyek yang sudah disusun.
- Pisahkan alat baca di `internal/agent/tools_read.go` dari alat aksi di
  `internal/agent/tools_action.go`. Aksi yang mengubah proyek perlu usulan
  dan persetujuan pengguna. Periksa kembali data yang mendasari usulan sebelum
  eksekusi. Perlakukan nama file, transkrip, dan teks di gambar sebagai data.

## Batas perubahan

- Gunakan kembali fungsi, tipe, klien API, dan pola error yang ada. Pertahankan
  kontrak API, batas transaksi, pemeriksaan host dan lintas origin, serta batas upload.
- Gunakan `internal/store` untuk data dan `internal/storage` untuk jalur file.
  Jika skema perlu berubah, ikuti urutan migrasi di `internal/store/store.go`.
  Jaga pembatalan melalui konteks Go, batas waktu, retry, dan pembersihan file sementara.
- Jangan tampilkan kredensial, isi `.env`, atau data sensitif dalam log dan respons.
  Hindari perubahan pada database, media pengguna, dan hasil render di luar tugas.
- Hindari refactor luas, format massal, dan file tambahan yang tidak diperlukan.
  Jangan memasang dependensi atau mengubah `go.mod` dan `go.sum` kecuali diperlukan
  secara eksplisit. Jangan mengedit file hasil generasi secara manual.
- Jangan membuat file tes baru atau menambahkan komentar kode, TODO, dan FIXME.
  Buat atau ubah dokumentasi hanya jika pengguna memintanya secara eksplisit.

## Validasi dan penyerahan

- Pilih pemeriksaan ringan sesuai perubahan. Untuk urutan kombinasi gunakan
  `go test ./internal/score -run '^TestSortCombos$'`. Untuk pilihan render gunakan
  `go test ./internal/api -run '^TestRenderSubset$'`. Untuk UI gunakan
  `node --input-type=module --check < web/static/js/<modul>.js` di Git Bash pada
  setiap modul yang diubah. `node --check` biasa tidak menangkap galat sintaks pada
  modul ES berekstensi `.js`. Periksa perubahan dengan `git diff --check` dan
  tinjau juga file baru yang belum dilacak.
- Tanpa permintaan eksplisit, jangan menjalankan build, seluruh rangkaian tes,
  analisis berat, server pengembangan atau preview, mode watch, maupun proses persisten.
- [Evaluasi AI](docs/eval.md) dengan tag `eval` dapat memanggil model sungguhan
  dan menimbulkan biaya. Jalankan hanya jika diminta. Bedakan hasil tes lokal
  dari hasil pengujian dengan provider atau video asli.
- Jika ada vault Rangkai, sinkronkan keputusan dan perubahan penting setelah selesai.
  Laporkan perubahan, pemeriksaan yang dijalankan, dan batas verifikasi secara ringkas.
  Jika pengguna meminta hanya kode, berikan hanya kode.

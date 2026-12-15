# Virtual Timeline Rangkai

**Rancangan pengembangan.** Tujuannya agar pengguna dan AI bisa
menyunting video berulang kali, memutar setiap draf, lalu mengekspor hanya
versi yang dipilih. Satu klip dapat dipakai dalam banyak draf tanpa membuat
salinan video untuk setiap susunan.

**Upload → Normalisasi per klip → Susun timeline → Preview dan revisi → Pilih draf → Ekspor**

## Apa yang berubah

| Tahap | Rangkai saat ini | Target Virtual Timeline |
| --- | --- | --- |
| Upload | Worker menormalkan klip sesuai format proyek. | Gunakan kembali hasil normalisasi selama revisi media tetap sama. |
| Susun | Generator membentuk kombinasi Hook, Body, dan CTA. | Pengguna atau AI menyusun daftar potongan berurutan, termasuk beberapa Body. |
| Preview | FFmpeg menyambung klip utuh dengan `-c copy` dan menyimpan MP4 gabungan sementara. | Browser memutar rentang klip langsung tanpa membuat MP4 per draf. |
| Edit | Edit klip bersama lewat `SetClipEdit` dapat memicu normalisasi dan render ulang output lama. | Potong, geser, ganti klip, dan atur volume dengan mengubah data draf saja. |
| Ekspor | Render memakai kunci kombinasi klasik. | FFmpeg memproses revisi draf yang dipilih setelah pengguna menekan **Render pilihan**. |

Normalisasi awal tetap membutuhkan komputasi. Penghematan terbesar berasal
dari penggunaan ulang media yang sama selama penyuntingan. Seratus variasi
dapat disimpan sebagai seratus daftar potongan tanpa seratus MP4 gabungan.

## 1. Simpan media per klip

Pertahankan file asli. Gunakan [normalisasi yang ada](../internal/media/normalize.go)
untuk menghasilkan MP4 H.264 dengan ukuran dan FPS tetap sesuai proyek,
audio AAC stereo 48 kHz, serta tingkat suara yang disesuaikan. Klip tanpa
audio mendapat jalur senyap agar waktu audio dan video tetap sejajar.

Mulai dengan memutar klip hasil normalisasi. Jika perangkat kesulitan memutar
atau berpindah posisi, sediakan **proxy** opsional per klip, misalnya
360 × 640 untuk proyek 1080 × 1920. Proxy harus mengikuti rasio, FPS, titik
nol, dan jumlah frame media normalisasi. Jika proxy belum siap, pemutar
dapat memakai media normalisasi. Ekspor selalu memakai versi berkualitas penuh.

## 2. Jadikan timeline sumber keputusan edit

Simpan urutan segmen, referensi media, rentang waktu, dan volume. Gunakan
konsep yang sama untuk edit manual, usulan AI, preview, dan ekspor.
Contoh berikut adalah usulan bentuk data untuk proyek 30 fps. Kontrak API
yang sudah berjalan tetap dijelaskan di [docs/api.md](api.md).

```json
{
  "draft_id": 42,
  "revision": 3,
  "name": "Masalah dan solusi",
  "segments": [
    { "clip_id": 3,  "media_revision": 1, "in_frame": 45, "out_frame": 135, "volume": 1.0 },
    { "clip_id": 7,  "media_revision": 2, "in_frame": 60, "out_frame": 300, "volume": 0.9 },
    { "clip_id": 12, "media_revision": 1, "in_frame": 0,  "out_frame": 120, "volume": 1.0 }
  ]
}
```

| Posisi di draf | Klip | Rentang pada media normalisasi | Durasi |
| --- | --- | --- | ---: |
| 0–3 detik | 3 | 1,5–4,5 detik | 3 detik |
| 3–11 detik | 7 | 2–10 detik | 8 detik |
| 11–15 detik | 12 | 0–4 detik | 4 detik |

- `in_frame` termasuk dalam potongan, `out_frame` adalah frame pertama
  setelah potongan. Frame dihitung dari nol pada klip hasil normalisasi.
  Gunakan FPS proyek untuk mengonversi masukan dalam detik ke batas frame.
- Durasi segmen adalah `(out_frame − in_frame) / fps`. Hitung posisi segmen
  dari jumlah frame sebelumnya. Untuk sambungan langsung pada contoh ini,
  totalnya 450 frame atau 15 detik.
- `volume` adalah pengali amplitudo segmen. Nilai 1 mempertahankan level
  normalisasi dan 0 membisukan segmen.
- Server memeriksa kepemilikan proyek, kesiapan klip, revisi media, volume
  yang valid, serta `0 ≤ in_frame < out_frame ≤ jumlah frame klip`.
  Tolak draf kosong dan referensi yang sudah kedaluwarsa.

## 3. Putar langsung di browser

Perluas `makePlayer` di [web/static/app.js](../web/static/app.js). Pertahankan
kontrol putar, geser waktu, putar sambungan, dan pilihan render. Jalur draf
memerlukan akses baca ke klip per revisi dengan dukungan HTTP Range.
Server memetakan ID ke lokasi media setelah memeriksa akses dan status klip.
Jangan menerima jalur file dari browser atau model.

1. Gunakan dua elemen HTML5 `<video>`. Pemutar A memainkan segmen aktif.
   Pemutar B menyiapkan klip berikutnya di titik masuk dan tetap senyap.
2. Saat mencapai batas keluar, tukar peran A dan B. Jika segmen berikutnya
   belum siap, jeda di batas dan tampilkan status memuat. Cegah audio ganda
   dan jangan memutar bagian yang seharusnya dipotong.
3. Saat pengguna menggeser posisi, cari segmen yang mencakup waktu tujuan.
   Pada contoh di atas, detik ke-8 draf berada di detik ke-7 klip 7.
   Abaikan hasil pemuatan lama jika pengguna berpindah draf atau posisi lagi.
4. Terapkan volume lewat Web Audio API. Potong rentang subtitle dan penanda
   analisis sesuai batas segmen, lalu geser ke waktu draf. Tampilkan sebagai
   lapisan terpisah agar revisi teks tidak memicu pemrosesan video.

Ukur jeda sambungan dan sinkronisasi suara pada perangkat sasaran. Dua pemutar
memungkinkan persiapan klip lebih awal, tetapi presisi setiap frame tetap
perlu diuji. Pertimbangkan WebCodecs jika kontrol waktu kurang presisi, serta
Canvas atau WebGL bila dibutuhkan untuk efek visual.

## 4. Sunting tanpa mengubah sumber

Jika pengguna meminta “pendekkan Body dua detik dari akhir”, ubah
`out_frame` klip 7 dari 300 menjadi 240. Durasi draf menjadi 13 detik dan
klip 12 mulai pada detik ke-9. Klip 7 di draf lain tetap sama.

- Simpan revisi draf agar pengguna dapat membatalkan atau mengulang edit.
  Jangan gunakan `SetClipEdit` untuk potongan khusus draf.
- AI memakai transkrip dan metadata visual yang sesuai dengan revisi klip
  untuk mengusulkan urutan, titik potong, dan alasan. Pengguna bisa mencoba
  usulan sebelum menyetujui perubahan pada draf. Server memvalidasi ulang
  revisi saat persetujuan agar usulan lama tidak menimpa edit terbaru.
- Perubahan potongan cukup memperbarui timeline dan penilaian yang terdampak.
  Gunakan kembali analisis klip. Saat ranking, perhitungkan hanya ucapan dan
  gambar dalam rentang terpilih. Detailnya ada di [roadmap AI](ranking.md).
- Jika draf atau media berubah, batalkan pilihan ekspor yang terdampak.
  Tandai hasil ekspor sebelumnya sebagai versi lama dan pertahankan filenya.

## 5. Ekspor hanya setelah dipilih

Antrean ekspor menerima identitas draf dan revisi yang sudah ditinjau.
Periksa kembali media saat pekerjaan dimulai. Jika revisi tidak cocok,
hentikan pekerjaan itu dan minta pengguna meninjau draf terbaru. Perubahan
selama ekspor tidak boleh mengubah isi pekerjaan yang sudah berjalan.

Gunakan FFmpeg dengan urutan, batas frame, audio, dan subtitle yang sama
dengan preview. Sambungan klip utuh yang kompatibel dapat memakai jalur
[`-c copy`](../internal/media/concat.go). Untuk potongan presisi di antara
keyframe, perubahan volume, atau subtitle permanen, proses dan encode ulang
jalur media yang perlu diubah saat ekspor.

Pertahankan [preview klasik](../internal/media/preview.go) dan hasil proyek
lama. Kunci kombinasi klasik tidak cukup untuk membedakan beberapa potongan
dari klip yang sama. Jangan meneruskan pilihan draf kosong sebagai permintaan
render klasik tanpa `combo_keys` karena API tersebut akan merender semua kombinasi.

## Urutan implementasi dan kriteria penerimaan

| Tahap | Hasil yang harus dapat diperiksa |
| --- | --- |
| 1. Virtual Timeline | Draf tersimpan dan dapat dibuka kembali dengan urutan, revisi, serta batas frame yang sama. |
| 2. Preview langsung | Putar, jeda, dan geser lintas segmen bekerja tanpa membuat MP4 gabungan atau menambah antrean render. |
| 3. Edit per draf | Potongan, volume, undo, dan redo tidak mengubah media sumber, draf lain, atau hasil ekspor lama. |
| 4. Penyusunan oleh AI | AI dapat mengusulkan beberapa Body dan potongan berbeda. Pengguna dapat memeriksa hasil sebelum menyetujui. |
| 5. Ranking | Skor dan bukti merujuk ke revisi draf serta rentang yang benar-benar diputar. |
| 6. Ekspor final | Dari beberapa draf, hanya revisi pilihan yang diekspor. Durasi, urutan, potongan, suara, dan waktu subtitle cocok dengan preview. |

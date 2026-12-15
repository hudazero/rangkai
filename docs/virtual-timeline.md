# Virtual Timeline Rangkai

**Sudah berjalan.** Pengguna dan AI bisa menyunting video berulang kali,
memutar setiap draf, lalu mengekspor hanya versi yang dipilih. Satu klip dapat
dipakai dalam banyak draf tanpa membuat salinan video untuk setiap susunan.
Dokumen ini menjelaskan cara kerjanya dan aturan yang harus dijaga. Proxy,
WebCodecs, dan Canvas masih berupa pilihan pengembangan. Kontrak API-nya ada di
[docs/api.md](api.md#draf-virtual-timeline).

**Upload → Normalisasi per klip → Susun timeline → Preview dan revisi → Pilih draf → Ekspor**

## Kombinasi klasik dan draf

| Tahap | Kombinasi klasik | Draf Virtual Timeline |
| --- | --- | --- |
| Upload | Worker menormalkan klip sesuai format proyek. | Memakai hasil normalisasi yang sama selama revisi medianya tetap. |
| Susun | Generator membentuk kombinasi Hook, Body, dan CTA dengan satu klip utuh per bagian. | Pengguna atau AI menyusun daftar potongan berurutan, termasuk beberapa Body. |
| Preview | Browser memutar klip utuh berurutan langsung dari hasil normalisasi. | Browser memutar rentang klip beserta kamera, transisi, dan lapisannya. |
| Edit | Edit klip bersama lewat `SetClipEdit` dapat memicu normalisasi dan render ulang output lama. | Potong, geser, ganti klip, atur volume, dan beri efek dengan mengubah data draf saja. |
| Ekspor | **Render pilihan** mengirim kunci kombinasi yang dicentang. | **Ekspor draf ini**, atau **Render pilihan** di panel ranking, mengantrekan revisi draf yang dipilih. |

Normalisasi awal tetap membutuhkan komputasi. Penghematan terbesar berasal
dari penggunaan ulang media yang sama selama penyuntingan. Seratus variasi
dapat disimpan sebagai seratus daftar potongan tanpa seratus MP4 gabungan.

## 1. Simpan media per klip

Pertahankan file asli. Gunakan [normalisasi yang ada](../internal/media/normalize.go)
untuk menghasilkan MP4 H.264 dengan ukuran dan FPS tetap sesuai proyek,
audio AAC stereo 48 kHz, serta tingkat suara yang disesuaikan. Klip tanpa
audio mendapat jalur senyap agar waktu audio dan video tetap sejajar.

Pemutar memakai klip hasil normalisasi. Ekspor memakai berkas yang sama.

**Belum dibuat: proxy.** Jika perangkat kesulitan memutar atau berpindah posisi,
sediakan **proxy** opsional per klip, misalnya 360 × 640 untuk proyek
1080 × 1920. Proxy harus mengikuti rasio, FPS, titik nol, dan jumlah frame media
normalisasi. Jika proxy belum siap, pemutar dapat memakai media normalisasi.
Ekspor tetap memakai versi berkualitas penuh.

## 2. Jadikan timeline sumber keputusan edit

Draf menyimpan urutan segmen, referensi media, rentang waktu, dan volume. Edit
manual, usulan AI, preview, dan ekspor memakai data yang sama. Contoh berikut
untuk proyek 30 fps. Segmen juga bisa memuat gerak kamera, transisi, B-roll, dan
teks layar; rinciannya di [objek Draft](api.md#objek-draft).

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
  totalnya 450 frame atau 15 detik. Transisi `dissolve` menumpuk dua segmen,
  jadi durasi draf berkurang sebanyak `frames` transisinya.
- `volume` adalah pengali amplitudo segmen. Nilai 1 mempertahankan level
  normalisasi dan 0 membisukan segmen.
- Server memeriksa kepemilikan proyek, kesiapan klip, revisi media, volume
  yang valid, serta `0 ≤ in_frame < out_frame ≤ jumlah frame klip`.
  Tolak draf kosong dan referensi yang sudah kedaluwarsa.

## 3. Putar langsung di browser

Pemutar draf ada di
[drafts/player.js](../web/static/js/pages/project/drafts/player.js). Pratinjau
kombinasi di [player.js](../web/static/js/pages/project/player.js) memakai
pemutar yang sama. Keduanya membaca klip lewat
[`GET /api/projects/{id}/clips/{clip}/media`](api.md#get-apiprojectsidclipsclipmedia),
yang mendukung HTTP Range dan memeriksa revisi. Server memetakan ID ke lokasi
media setelah memeriksa akses dan status klip. Jangan menerima jalur file dari
browser atau model.

1. Gunakan dua elemen HTML5 `<video>` untuk segmen dan satu elemen senyap untuk
   B-roll. Pemutar A memainkan segmen aktif. Pemutar B menyiapkan klip berikutnya
   di titik masuk tanpa suara, lalu ikut berbunyi dengan volume naik hanya selama
   transisi `dissolve`.
2. Saat mencapai batas keluar, tukar peran A dan B. Jika segmen berikutnya
   belum siap, jeda di batas dan tampilkan status memuat. Cegah audio ganda
   dan jangan memutar bagian yang seharusnya dipotong.
3. Saat pengguna menggeser posisi, cari segmen yang mencakup waktu tujuan.
   Pada contoh di atas, detik ke-8 draf berada di detik ke-7 klip 7.
   Abaikan hasil pemuatan lama jika pengguna berpindah draf atau posisi lagi.
4. Terapkan volume langsung pada elemen `<video>`. Potong rentang subtitle sesuai
   batas segmen, lalu geser ke waktu draf. Tampilkan sebagai lapisan terpisah agar
   revisi teks tidak memicu pemrosesan video. Penanda lintasan produk hanya ada di
   preview kombinasi klasik.

Ukur jeda sambungan dan sinkronisasi suara pada perangkat sasaran. Dua pemutar
memungkinkan persiapan klip lebih awal, tetapi presisi setiap frame tetap
perlu diuji. WebCodecs bisa dipertimbangkan jika kontrol waktu kurang presisi,
serta Canvas atau WebGL untuk efek yang lebih rumit. Ketiganya belum dipakai.

## 4. Sunting tanpa mengubah sumber

Jika pengguna meminta “pendekkan Body dua detik dari akhir”, ubah
`out_frame` klip 7 dari 300 menjadi 240. Durasi draf menjadi 13 detik dan
klip 12 mulai pada detik ke-9. Klip 7 di draf lain tetap sama.

- **Urungkan** dan **Ulangi** memakai riwayat sementara di browser, paling banyak
  60 langkah, yang kosong lagi saat draf dibuka atau diganti. Server hanya
  menyimpan isi terbaru, dan nomor revisinya dipakai untuk mendeteksi konflik
  serta menandai ekspor. Jangan gunakan `SetClipEdit` untuk potongan khusus draf.
- AI memakai transkrip dan metadata visual yang sesuai dengan revisi klip
  untuk mengusulkan urutan, titik potong, dan alasan. Pengguna bisa mencoba
  usulan sebelum menyetujui perubahan pada draf. Server memvalidasi ulang
  revisi saat persetujuan agar usulan lama tidak menimpa edit terbaru.
- Perubahan potongan cukup memperbarui timeline dan penilaian yang terdampak.
  Gunakan kembali analisis klip. Saat ranking, perhitungkan hanya ucapan dan
  gambar dalam rentang terpilih. Detailnya ada di [ranking AI](ranking.md).
- Jika draf atau media berubah, batalkan pilihan ekspor yang terdampak. Hasil
  ekspor sebelumnya tetap ada dengan nomor revisi di labelnya.

## 5. Ekspor hanya setelah dipilih

Antrean ekspor menerima identitas draf dan revisi yang sudah ditinjau.
Periksa kembali media saat pekerjaan dimulai. Jika revisi tidak cocok,
hentikan pekerjaan itu dan minta pengguna meninjau draf terbaru. Perubahan
selama ekspor tidak boleh mengubah isi pekerjaan yang sudah berjalan.

Ekspor memakai urutan, batas frame, audio, dan subtitle yang sama dengan
preview. [RenderTimeline](../internal/media/timeline.go) selalu meng-encode ulang
supaya potongan tepat di frame yang dipilih. Sambungan cepat
[`-c copy`](../internal/media/concat.go) hanya dipakai untuk kombinasi klasik.

Output draf dan output kombinasi disimpan terpisah, karena kunci kombinasi klasik
tidak cukup untuk membedakan beberapa potongan dari klip yang sama. Render
kombinasi tidak menghapus output draf. Permintaan render klasik tanpa
`combo_keys` ditolak.

## Kriteria penerimaan

Keenam tahap sudah ada di kode. Gunakan tabel ini untuk memeriksa perubahan
berikutnya.

| Tahap | Hasil yang harus dapat diperiksa |
| --- | --- |
| 1. Virtual Timeline | Draf tersimpan dan dapat dibuka kembali dengan urutan, revisi, serta batas frame yang sama. |
| 2. Preview langsung | Putar, jeda, dan geser lintas segmen bekerja tanpa membuat MP4 gabungan atau menambah antrean render. |
| 3. Edit per draf | Potongan, volume, undo, dan redo tidak mengubah media sumber, draf lain, atau hasil ekspor lama. |
| 4. Penyusunan oleh AI | AI dapat mengusulkan beberapa Body dan potongan berbeda. Pengguna dapat memeriksa hasil sebelum menyetujui. |
| 5. Ranking | Skor dan bukti merujuk ke revisi draf serta rentang yang benar-benar diputar. |
| 6. Ekspor final | Dari beberapa draf, hanya revisi pilihan yang diekspor. Durasi, urutan, potongan, suara, dan waktu subtitle cocok dengan preview. |

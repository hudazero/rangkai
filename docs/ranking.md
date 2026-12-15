# Roadmap penyusunan video oleh AI dan ranking Rangkai

**Prioritas pertama adalah [Virtual Timeline](virtual-timeline.md).**
Pengguna perlu bisa menyimpan, memutar, dan merevisi draf tanpa membuat
MP4 gabungan untuk setiap susunan. AI kemudian memakai timeline yang sama
untuk merancang cerita, memilih klip, dan menentukan titik potong. Ranking
membantu pengguna membandingkan draf sebelum memilih video untuk diekspor.

**Target alur utama**

Upload → Normalisasi dan analisis → AI menyusun draf → Validasi → Ranking → Preview dan revisi → Pilih video → Render pilihan

## Kondisi saat ini dan arah pengembangan

Saat ini tombol **Susun kombinasi** menjalankan
[`POST /api/projects/{id}/arrange`](api.md#post-apiprojectsidarrange).
Server menandai proyek sudah disusun dan membangunkan worker.
[`combo.Generate`](../internal/combo/combo.go) membentuk semua kombinasi
dengan satu klip per bagian yang terisi, mengikuti urutan Hook → Body → CTA.
Jika tersedia 5 Hook, 5 Body, dan 5 CTA yang valid, ada 125 kombinasi.

Rangkai menilai sambungan antarklip dan memeriksa konsistensi fakta antara
Hook dan CTA. Untuk tiap klip asal, maksimal dua kandidat teratas yang dinilai
kuat atau cukup bisa diperiksa langsung dengan gambar sambungan.

[`score.Build`](../internal/score/build.go) menggabungkan penilaian dan
mengurutkan kombinasi berdasarkan status, kecocokan sambungan, skor setelah
penalti, lalu skor kreatif. AI belum membuat timeline sendiri. Dua kombinasi
bisa sama-sama mendapat skor 100 karena tidak ditemukan masalah, meski
kekuatan pembukanya berbeda.

Target berikutnya adalah menjadikan **Susun dengan AI** sebagai mode utama.
Pertahankan **Semua kombinasi** sebagai mode alternatif untuk pengguna yang
ingin menjelajahi seluruh kombinasi klasik. Jika layanan AI tidak tersedia,
jelaskan kendalanya dan tawarkan mode alternatif secara eksplisit.

## Prioritas pengembangan

Bangun timeline, pemutar langsung, dan edit per draf terlebih dahulu.
Lanjutkan dengan penyusunan oleh AI, ranking, dan ekspor revisi terpilih.
Bobot dan batas kandidat di bawah merupakan usulan awal.

| Prioritas | Fitur | Hasil yang dituju |
| --- | --- | --- |
| P0 | Virtual Timeline | Setiap draf menyimpan daftar potongan yang merujuk media hasil normalisasi. |
| P0 | Preview langsung dan edit per draf | Browser memutar klip tanpa membuat MP4 gabungan. Perubahan hanya memengaruhi draf terkait. |
| P0 | Penyusunan draf oleh AI | AI merancang alur cerita, memilih klip, menyusun beberapa Body bila perlu, dan menentukan titik potong. |
| P0 | Skor berbobot | Kualitas kreatif ikut menentukan urutan utama. |
| P0 | Penilaian video utuh | AI memeriksa alur Hook, Body, dan CTA sebagai satu cerita. |
| P0 | Ranking bertahap | Pemeriksaan AI yang lebih mahal hanya untuk kandidat teratas. |
| P0 | Penanganan masalah fatal | Konflik produk atau fakta yang terbukti menghalangi rekomendasi. |
| P0 | Ekspor revisi pilihan | FFmpeg memakai urutan dan potongan dari revisi yang ditinjau dan dipilih pengguna. |
| P1 | Mode tujuan konten | Pengguna bisa memilih aspek yang diprioritaskan. |
| P1 | Rincian skor dan keyakinan AI | Pengguna bisa melihat alasan, bukti, dan bagian yang perlu dicek. |
| P1 | Best Variations | Pengguna bisa membandingkan variasi untuk pengujian A/B. |

## P0 · Penyusunan draf oleh AI

1. **Pahami bahan.** Gunakan transkrip bertanda waktu, deskripsi visual,
   kemunculan produk, gerakan, ekspresi, serta jeda audio yang tersedia.
   Gunakan kembali analisis yang masih sesuai dengan revisi klip dan versi
   model. Klip tanpa ucapan dapat dipakai untuk memperlihatkan produk.
2. **Rancang cerita.** AI meninjau ringkasan semua klip yang layak dan memilih
   beberapa konsep yang didukung materi. Misalnya, tunjukkan masalah terlebih
   dahulu lalu peragakan solusinya, atau mulai langsung dari demonstrasi.
3. **Susun timeline.** Untuk setiap konsep, AI memilih klip, menentukan
   urutan segmen, dan memberi waktu masuk serta keluar. Satu draf bisa memakai
   beberapa Body. AI boleh melewati bahan yang tidak mendukung cerita.
4. **Periksa hasil.** AI menilai apakah urutan ini memenuhi janji pembuka,
   memperlihatkan produk pada saat yang tepat, dan mengantar penonton ke CTA.
   Jelaskan alasan pemilihan dan tandai bagian yang perlu ditinjau pengguna.

Contoh dua draf dari bahan yang sama. Waktu dalam kurung adalah detik pada
klip setelah normalisasi, dihitung dari awal masing-masing klip.

| Konsep | Urutan dan rentang klip | Durasi |
| --- | --- | ---: |
| Masalah dan solusi | H3 (0–3) → B2 (1–6) → B5 (0–4) → C1 (0–3) | 15 detik |
| Demonstrasi singkat | H1 (0–2) → B5 (2–7) → C3 (1–4) | 10 detik |

Pada contoh ini, B5 dipakai dengan dua potongan berbeda. Mengubah potongan
B5 di satu draf harus mempertahankan B5 di draf lain dan file sumbernya.

## P0 · Validasi, preview, dan render draf

- **Draf menyimpan keputusan editorial.** Simpan konsep, alasan, dan daftar
  segmen berurutan. Setiap segmen merujuk ID klip, revisi media, waktu masuk,
  dan waktu keluar. Hitung durasi dari rentang yang dipakai. Bedakan draf
  dengan urutan atau rentang berbeda walaupun ID klipnya sama.
- **Server memvalidasi usulan.** Pastikan semua klip milik proyek, siap,
  dan layak digunakan. Setiap segmen harus memenuhi
  `0 ≤ waktu masuk < waktu keluar ≤ durasi klip`. Tolak referensi atau
  rentang yang salah sebelum preview. Periksa kembali revisi saat render.
- **Potongan berlaku per draf.** Hindari `SetClipEdit` untuk potongan draf,
  karena fungsi itu mengubah klip bersama dan dapat mengantrekan render ulang
  output lama. Simpan perubahan draf tanpa mengubah media sumber.
- **Preview dan render membaca revisi draf yang sama.** Browser memutar
  rentang media normalisasi atau proxy sesuai [Virtual Timeline](virtual-timeline.md).
  Saat ekspor, FFmpeg mengambil rentang yang sama dari media normalisasi
  berkualitas penuh. Waktu subtitle mengikuti potongan dan posisi segmen.
- **Pengguna memilih hasil.** Penyusunan, penilaian, dan preview tidak
  mencentang atau merender video otomatis. Jika draf atau klipnya berubah,
  batalkan pilihan terkait dan minta pengguna memeriksa preview terbaru.
  Render hanya revisi yang dipilih melalui **Render pilihan**.

Kunci kombinasi klasik hanya mewakili satu klip per bagian. Dukungan untuk
beberapa Body dan rentang per draf memerlukan perubahan penyimpanan, preview,
serta render. Pertahankan akses ke kombinasi dan output proyek lama.

## P0 · Skor berbobot

Bobot awal untuk mode **Balanced** berjumlah 100%.

| Aspek | Bobot | Pertanyaan penilaian |
| --- | ---: | --- |
| Kekuatan Hook | 20% | Apakah pembuka memberi alasan untuk terus menonton? |
| Kesinambungan cerita dan ucapan | 20% | Apakah tiap bagian melanjutkan gagasan sebelumnya? |
| Kontinuitas visual | 15% | Apakah produk, posisi, gestur, dan latar tetap masuk akal saat klip berganti? |
| Potensi retensi | 15% | Apakah tempo dan perkembangan adegan menjaga perhatian? |
| Kesesuaian produk dan pesan | 10% | Apakah demonstrasi mendukung manfaat yang disampaikan? |
| Sinkronisasi audio-visual | 10% | Apakah produk terlihat saat kalimat yang menyebutnya diucapkan? |
| Kekuatan CTA | 5% | Apakah ajakan bertindak jelas dan sesuai dengan isi video? |
| Kualitas transisi dan titik potong | 5% | Apakah sambungan menjaga keutuhan kalimat dan gerakan? |

Setiap aspek memakai skala 0–100. Skor dasar dihitung dengan
`Σ(nilai × bobot) / Σ(bobot yang dinilai)`.

- Jika suatu aspek tidak berlaku, keluarkan bobotnya. Misalnya, video tanpa
  ucapan tidak memerlukan pemeriksaan waktu penyebutan produk.
- Jika bukti yang diperlukan belum tersedia, tandai penilaian sebagai
  sementara dan tampilkan bagian yang belum diperiksa.
- Potensi retensi merupakan perkiraan dari isi video.

## P0 · Penilaian video utuh dan penghematan token

1. Mulai dari draf valid yang disusun AI. Mode utama bisa langsung menilai
   draf tersebut tanpa membuat seluruh kombinasi Hook × Body × CTA.
2. Pisahkan draf dengan masalah fatal yang sudah terbukti. Hitung skor awal
   dari bukti pada rentang yang dipakai. Abaikan ucapan dan gambar yang
   terpotong dari draf.
3. **Top 20** — AI meninjau setiap cerita secara utuh, termasuk sambungan
   Body ke Body, pengulangan, janji Hook, dan relevansi CTA.
4. **Top 5** — Periksa gambar di titik potong yang masih meragukan. Gunakan
   kembali hasil pemeriksaan bila revisi klip dan batas sambungannya sama.
5. Perbarui skor dan tampilkan urutan akhir beserta alasan dan preview.
   Jika kandidat lebih sedikit dari batas tahap, periksa yang tersedia.

Contoh kasus yang perlu terdeteksi adalah Hook menjanjikan tiga manfaat,
Body hanya membahas satu, lalu CTA langsung mengajak membeli. Masing-masing
sambungan bisa terasa lancar, tetapi janji pembuka belum terpenuhi.

## P0 · Masalah fatal dan penalti

| Temuan yang didukung bukti | Perlakuan yang diusulkan |
| --- | --- |
| Produk berbeda tanpa penjelasan | Tidak direkomendasikan |
| Harga atau klaim saling bertentangan | Tidak direkomendasikan |
| Janji pembuka tidak terjawab | −25 poin |
| Kalimat terpotong | −20 poin |
| Perubahan visual yang mengganggu | −15 poin |
| Informasi berulang | −10 poin |
| Jeda terlalu panjang | −5 poin |

Hitung satu temuan hanya sekali. Jika dampaknya sudah masuk ke nilai aspek,
jangan kurangi skor lagi untuk alasan yang sama. Batasi skor akhir pada
0–100. Kombinasi yang tidak direkomendasikan tetap bisa diperiksa manual.
Jika bukti belum cukup, gunakan status **Cek dulu**.

## P1 · Mode tujuan konten

| Mode | Aspek yang diutamakan |
| --- | --- |
| Balanced | Keseimbangan semua aspek sesuai bobot awal |
| Viral | Hook, kejutan, dan potensi retensi |
| Sales | Kejelasan manfaat produk, demonstrasi, dan CTA |
| UGC | Kesan alami, ekspresi, dan kredibilitas penyampaian |
| Storytelling | Alur cerita, perkembangan emosi, dan penyelesaian |
| Product Showcase | Detail produk, komposisi, dan kejelasan visual |

## P1 · Hasil ranking dan preview

**Top Ranking** menampilkan draf dengan skor tertinggi. Setiap hasil memuat
konsep, urutan klip, potongan, durasi, skor total, rincian per aspek, alasan
utama, dan penanda waktu yang bisa diputar untuk memeriksa masalah. Tampilkan
tingkat keyakinan secara terpisah berdasarkan kelengkapan dan konsistensi bukti.

**Best Variations** menampilkan pilihan berkualitas dengan variasi Hook,
Body, atau CTA. Untuk menguji dua pembuka, misalnya, bandingkan H1–B3–C2
dengan H4–B3–C2 agar Body dan CTA tetap sama.

Kedua daftar menggunakan alur yang sama. Pengguna membuka preview, memeriksa
sambungan, mencentang video yang diinginkan, lalu menekan **Render pilihan**.

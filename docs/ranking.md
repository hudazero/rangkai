# Penyusunan video oleh AI dan ranking Rangkai

**Semua fitur P0 dan P1 di dokumen ini sudah berjalan** di atas
[Virtual Timeline](virtual-timeline.md). Pengguna bisa menyimpan, memutar, dan
merevisi draf tanpa membuat MP4 gabungan untuk setiap susunan. AI memakai
timeline yang sama untuk merancang cerita, memilih klip, dan menentukan titik
potong. Ranking membantu pengguna membandingkan draf sebelum memilih video untuk
diekspor.

**Alur draf**

Upload → Normalisasi dan analisis → AI menyusun draf → Validasi → Ranking → Preview dan revisi → Pilih video → Render pilihan

## Dua cara menyusun

Tombol **Susun kombinasi** menjalankan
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
penalti, lalu skor kreatif. Dua kombinasi bisa sama-sama mendapat skor 100
karena tidak ditemukan masalah, meski kekuatan pembukanya berbeda.

**Susun dengan AI** di panel **Draf video** membuat timeline sendiri lewat
Asisten, lalu **Ranking draf AI** menilai draf secara utuh dengan skor berbobot.
Keduanya berdampingan dengan kombinasi klasik dan memerlukan model AI. Tanpa
model, pengguna tetap bisa menyusun draf sendiri dan memakai **Susun kombinasi**.

## Fitur yang sudah ada

Bobot, batas, dan penalti di dokumen ini mengikuti kode di
[internal/score](../internal/score/drafts.go). Kontrak API-nya ada di
[docs/api.md](api.md#draf-virtual-timeline).

| Prioritas | Fitur | Hasil |
| --- | --- | --- |
| P0 | Virtual Timeline | Setiap draf menyimpan daftar potongan yang merujuk media hasil normalisasi. |
| P0 | Preview langsung dan edit per draf | Browser memutar klip tanpa membuat MP4 gabungan. Perubahan hanya memengaruhi draf terkait. |
| P0 | Penyusunan draf oleh AI | AI merancang alur cerita, memilih klip, menyusun beberapa Body bila perlu, dan menentukan titik potong. |
| P0 | Skor berbobot | Kualitas kreatif ikut menentukan urutan utama. |
| P0 | Penilaian video utuh | AI memeriksa alur Hook, Body, dan CTA sebagai satu cerita. |
| P0 | Ranking bertahap | Pemeriksaan gambar sambungan bersifat opsional dan hanya untuk draf teratas. |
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

- **Draf menyimpan keputusan editorial.** Draf memuat nama, nomor revisi, dan
  daftar segmen berurutan. Alasan AI hanya tampil di kartu usulan Asisten.
  Setiap segmen merujuk ID klip, revisi media, waktu masuk,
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
  rentang media hasil normalisasi sesuai [Virtual Timeline](virtual-timeline.md).
  Saat ekspor, FFmpeg mengambil rentang yang sama dari media normalisasi
  berkualitas penuh. Waktu subtitle mengikuti potongan dan posisi segmen.
- **Pengguna memilih hasil.** Penyusunan, penilaian, dan preview tidak
  mencentang atau merender video otomatis. Jika draf atau klipnya berubah,
  batalkan pilihan terkait dan minta pengguna memeriksa preview terbaru.
  Render hanya revisi yang dipilih melalui **Render pilihan**.

Kunci kombinasi klasik hanya mewakili satu klip per bagian. Karena itu draf
disimpan dan dirender terpisah dari kombinasi. Pertahankan akses ke kombinasi
dan output proyek lama.

## P0 · Skor berbobot

Bobot untuk mode **Balanced** berjumlah 100%.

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
- Skor akhir adalah skor dasar × `(40 + 0,6 × bukti) / 100`. `bukti` adalah
  persentase kelengkapan bukti, jadi draf yang bahannya belum lengkap dinilai
  lebih rendah daripada draf serupa yang buktinya utuh.
- Jika kelengkapan bukti di bawah 40%, skor ditandai **(sementara)**, aspek yang
  belum dinilai diisi perkiraan lokal, dan draf ditempatkan setelah draf yang
  buktinya lebih lengkap.
- Potensi retensi merupakan perkiraan dari isi video.

## P0 · Penilaian video utuh dan penghematan token

1. Pengguna memilih draf yang akan dinilai, paling banyak 16 sekaligus. Draf
   dinilai langsung tanpa membuat seluruh kombinasi Hook × Body × CTA.
2. Skor lokal dihitung dari peran segmen pembuka dan penutup, adanya Body, tepi
   hitam atau beku, rentang berulang, durasi, dan nilai kreatif klip asal. Skor
   ini hanya mengisi aspek yang belum dinilai saat bukti di bawah 40%. Bahan untuk
   AI dibatasi pada ucapan dan gambar di rentang yang dipakai. Jika rentang itu
   tidak punya deskripsi gambar, ringkasan visual klip asal dikirim sebagai
   petunjuk lemah.
3. AI meninjau setiap cerita secara utuh, termasuk sambungan Body ke Body,
   pengulangan, janji Hook, dan relevansi CTA.
4. Jika **Cek gambar sambungan** dicentang, gambar di titik potong diperiksa
   untuk maksimal lima draf teratas tanpa konflik. Batasnya 12 sambungan, dan
   dua per klip asal. Hasil pemeriksaan dipakai lagi bila revisi klip dan batas
   sambungannya sama.
5. Skor diperbarui, lalu urutan akhir tampil beserta alasan dan preview.

Contoh kasus yang perlu terdeteksi adalah Hook menjanjikan tiga manfaat,
Body hanya membahas satu, lalu CTA langsung mengajak membeli. Masing-masing
sambungan bisa terasa lancar, tetapi janji pembuka belum terpenuhi.

## P0 · Masalah fatal dan penalti

Masalah cerita membatasi nilai aspek **Kesinambungan cerita** ke
`100 − jumlah penalti`, bukan mengurangi skor akhir secara langsung.

| Temuan yang didukung kutipan | Penalti | Perlakuan |
| --- | ---: | --- |
| Produk berbeda | 100 | Skor dasar paling tinggi 50 dan **Tidak direkomendasikan** |
| Fakta bertentangan | 100 | Skor dasar paling tinggi 50 dan **Tidak direkomendasikan** |
| Merujuk hal yang belum disebut | 45 | Membatasi nilai cerita |
| Janji atau pertanyaan belum dijawab | 35 | Membatasi nilai cerita |
| CTA tidak terhubung dengan isi | 35 | Membatasi nilai cerita |
| Pembukaan dobel | 25 | Membatasi nilai cerita |
| Sudah menutup sebelum selesai | 25 | Membatasi nilai cerita |
| Kalimat diulang | 25 | Membatasi nilai cerita |

Temuan yang hanya didukung deskripsi gambar berpenalti paling besar 25 dan tidak
membuat draf ditandai **Tidak direkomendasikan**. Setiap jenis temuan dihitung
sekali, dan paling banyak tiga temuan yang dipakai per draf. Draf yang tidak
direkomendasikan berada di urutan bawah, tetapi tetap bisa diperiksa dan dirender.
Peringatan yang tidak mengubah urutan ditampilkan sebagai **Cek dulu**.

## P1 · Mode tujuan konten

Mode hanya mengubah bobot aspek. AI menilai aspek yang sama untuk semua mode.

| Mode | Bobot terbesar |
| --- | --- |
| Balanced | Sesuai bobot awal di atas |
| Viral | Hook 30% dan retensi 30% |
| Sales | Pesan 25%, alur cerita 15%, dan CTA 15% |
| UGC | Alur cerita 20%, pesan 20%, hook 15%, dan retensi 15% |
| Storytelling | Alur cerita 40% dan retensi 15% |
| Product Showcase | Visual 30%, pesan 20%, dan sinkronisasi 20% |

## P1 · Hasil ranking dan preview

**Ranking draf AI** menampilkan draf dengan skor tertinggi. Setiap hasil memuat
konsep, urutan klip, potongan, durasi, skor total, rincian per aspek, alasan
utama, dan penanda waktu yang bisa diputar untuk memeriksa masalah. Tampilkan
tingkat keyakinan secara terpisah berdasarkan kelengkapan dan konsistensi bukti.

**Best Variations** menampilkan pilihan berkualitas dengan variasi Hook,
Body, atau CTA. Untuk menguji dua pembuka, misalnya, bandingkan H1–B3–C2
dengan H4–B3–C2 agar Body dan CTA tetap sama.

Di kedua daftar, **Buka draf** membuka preview untuk memeriksa sambungan. Centang
video yang diinginkan di daftar peringkat, lalu tekan **Render pilihan**. Best
Variations tidak punya kotak centang.

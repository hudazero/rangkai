// Package disk membaca sisa ruang penyimpanan, supaya server berhenti
// mengambil pekerjaan sebelum disk penuh (file video setengah jadi dan
// database yang gagal menulis jauh lebih repot dibereskan).
package disk

// MB adalah 1 mebibyte, satuan yang dipakai di konfigurasi dan pesan.
const MB = 1 << 20

// Free mengembalikan sisa ruang (byte) yang bisa dipakai proses ini di
// volume tempat path berada.
func Free(path string) (uint64, error) {
	return free(path)
}

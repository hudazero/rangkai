package agent

import "sync"

// Hub memberi tahu stream SSE bahwa ada event baru di proyek. Hub tidak
// membawa isi event; pelanggan membaca event dari store (EventsAfter).
type Hub struct {
	mu     sync.Mutex
	subs   map[int64]map[chan struct{}]struct{}
	closed chan struct{}
	once   sync.Once
}

// NewHub membuat Hub kosong.
func NewHub() *Hub {
	return &Hub{subs: map[int64]map[chan struct{}]struct{}{}, closed: make(chan struct{})}
}

// Subscribe mendaftarkan pelanggan proyek. Kanal ber-buffer 1, jadi
// beberapa Notify beruntun cukup membangunkan pelanggan sekali. cancel wajib
// dipanggil saat stream selesai.
func (h *Hub) Subscribe(projectID int64) (ch <-chan struct{}, cancel func()) {
	c := make(chan struct{}, 1)
	h.mu.Lock()
	m := h.subs[projectID]
	if m == nil {
		m = map[chan struct{}]struct{}{}
		h.subs[projectID] = m
	}
	m[c] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return c, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if m := h.subs[projectID]; m != nil {
				delete(m, c)
				if len(m) == 0 {
					delete(h.subs, projectID)
				}
			}
		})
	}
}

// Notify membangunkan semua pelanggan proyek tanpa pernah memblok.
func (h *Hub) Notify(projectID int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs[projectID] {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Closed ditutup saat server berhenti; stream SSE kembali saat kanal ini
// tertutup.
func (h *Hub) Closed() <-chan struct{} { return h.closed }

// Close menutup Closed. Aman dipanggil lebih dari sekali.
func (h *Hub) Close() {
	h.once.Do(func() { close(h.closed) })
}

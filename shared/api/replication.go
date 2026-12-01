package api

import "time"

// ReplicationStatus adalah respons GET /replication/status (hanya server mode replica).
// DataAsOf = waktu pesan terakhir dari PC apotek (data di replica selengkap sampai saat itu; pesan keepalive juga
// dihitung, jadi saat PC apotek sepi nilainya tetap segar). LagSeconds = sekarang - DataAsOf.
// Active = false bila tidak ada langganan replikasi yang berjalan (PC apotek mati, atau langganan belum dibuat).
type ReplicationStatus struct {
	Active     bool       `json:"active"`
	DataAsOf   *time.Time `json:"data_as_of"`
	LagSeconds *int64     `json:"lag_seconds"`
}

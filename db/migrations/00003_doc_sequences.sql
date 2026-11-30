-- Penomoran dokumen yang dibuat server (Task 1.5): satu baris per (outlet, prefix, periode).
-- prefix = kode stasiun kasir (devices.code) atau "W"; period = YYMM menurut outlets.timezone.
-- Nomor diambil dengan INSERT ... ON CONFLICT DO UPDATE di transaksi yang sama dengan posting
-- dokumen: baris ini terkunci sampai commit, jadi nomor berurutan tanpa lompat dan tanpa ganda,
-- dan rollback ikut mengembalikan nomornya.
CREATE TABLE doc_sequences (
  outlet_id  uuid        NOT NULL REFERENCES outlets(id),
  prefix     varchar(20) NOT NULL,
  period     char(4)     NOT NULL,
  last_value integer     NOT NULL CHECK (last_value >= 0),
  PRIMARY KEY (outlet_id, prefix, period)
);

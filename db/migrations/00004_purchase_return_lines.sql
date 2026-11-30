-- Retur pembelian (Task 1.6, dilengkapi): baris retur menunjuk baris faktur asal yang dikembalikan.
-- Header retur sudah punya purchases.ref_purchase_id; kolom ini menambah penunjuk per baris, dipakai untuk
-- menghitung qty dan nilai yang sudah diretur per baris faktur.
ALTER TABLE purchase_lines ADD COLUMN ref_line_id uuid REFERENCES purchase_lines(id);
CREATE INDEX purchase_lines_ref_line ON purchase_lines (ref_line_id) WHERE ref_line_id IS NOT NULL;

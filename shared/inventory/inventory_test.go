package inventory

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// UUID deterministik agar urutan ID bisa diuji (membandingkan byte-nya).
var (
	uA = uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-0000000000a1")
	uB = uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-0000000000b1")
	uC = uuid.MustParse("cccccccc-cccc-cccc-cccc-0000000000c1")
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

var t0 = time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

// deq membandingkan dua desimal dengan .Equal (bukan operator ==), karena
// representasi internal shopspring bisa beda untuk nilai yang sama.
func TestAllocateOutSatuBatch(t *testing.T) {
	batches := []Batch{
		{ID: uA, ReceivedAt: t0, UnitCost: d("100.5000"), Remaining: d("10")},
	}
	allocs, deficit, err := AllocateOut(batches, d("4"))
	if err != nil {
		t.Fatal(err)
	}
	if !deficit.IsZero() {
		t.Errorf("defisit = %s, ingin 0", deficit)
	}
	if len(allocs) != 1 || allocs[0].BatchID != uA || !allocs[0].Qty.Equal(d("4")) || !allocs[0].UnitCost.Equal(d("100.5000")) {
		t.Errorf("alokasi salah: %+v", allocs)
	}
}

func TestAllocateOutLintasTigaBatch(t *testing.T) {
	batches := []Batch{
		{ID: uA, ReceivedAt: t0, UnitCost: d("10"), Remaining: d("3")},
		{ID: uB, ReceivedAt: t0.Add(time.Hour), UnitCost: d("20"), Remaining: d("4")},
		{ID: uC, ReceivedAt: t0.Add(2 * time.Hour), UnitCost: d("30"), Remaining: d("5")},
	}
	allocs, deficit, err := AllocateOut(batches, d("8"))
	if err != nil {
		t.Fatal(err)
	}
	if !deficit.IsZero() {
		t.Errorf("defisit = %s, ingin 0", deficit)
	}
	mu := map[uuid.UUID]decimal.Decimal{}
	for _, a := range allocs {
		mu[a.BatchID] = mu[a.BatchID].Add(a.Qty)
	}
	if !mu[uA].Equal(d("3")) || !mu[uB].Equal(d("4")) || !mu[uC].Equal(d("1")) {
		t.Errorf("pembagian salah: %+v", mu)
	}
}

func TestAllocateOutTepatMenghabiskanBatch(t *testing.T) {
	batches := []Batch{
		{ID: uA, ReceivedAt: t0, UnitCost: d("1"), Remaining: d("3")},
		{ID: uB, ReceivedAt: t0.Add(time.Hour), UnitCost: d("2"), Remaining: d("4")},
		{ID: uC, ReceivedAt: t0.Add(2 * time.Hour), UnitCost: d("3"), Remaining: d("5")},
	}
	allocs, deficit, err := AllocateOut(batches, d("12"))
	if err != nil {
		t.Fatal(err)
	}
	if !deficit.IsZero() {
		t.Errorf("defisit = %s, ingin 0 (tepas habis)", deficit)
	}
	if len(allocs) != 3 {
		t.Errorf("harus mengambil dari 3 batch, dapat %d", len(allocs))
	}
}

func TestAllocateOutDefisit(t *testing.T) {
	// Defisit sebagian: stok 3, jual 10.
	batches := []Batch{
		{ID: uA, ReceivedAt: t0, UnitCost: d("5"), Remaining: d("3")},
	}
	allocs, deficit, err := AllocateOut(batches, d("10"))
	if err != nil {
		t.Fatal(err)
	}
	if len(allocs) != 1 || !allocs[0].Qty.Equal(d("3")) {
		t.Errorf("alokasi harus 3 dari batch %s, dapat %+v", uA, allocs)
	}
	if !deficit.Equal(d("7")) {
		t.Errorf("defisit = %s, ingin 7", deficit)
	}

	// Defisit penuh: stok nol.
	empty := []Batch{{ID: uA, ReceivedAt: t0, UnitCost: d("5"), Remaining: decimal.Zero}}
	if _, deficit, err := AllocateOut(empty, d("2")); err != nil || !deficit.Equal(d("2")) {
		t.Errorf("defisit penuh: deficit=%s err=%v", deficit, err)
	}
}

func TestAllocateOutUrutanStabil(t *testing.T) {
	// ReceivedAt sama: urutan berdasarkan ID (byte-wise naik).
	batches := []Batch{
		{ID: uB, ReceivedAt: t0, UnitCost: d("1"), Remaining: d("2")},
		{ID: uA, ReceivedAt: t0, UnitCost: d("2"), Remaining: d("2")},
		{ID: uC, ReceivedAt: t0, UnitCost: d("3"), Remaining: d("2")},
	}
	allocs, _, err := AllocateOut(batches, d("4"))
	if err != nil {
		t.Fatal(err)
	}
	if len(allocs) != 2 || allocs[0].BatchID != uA || allocs[1].BatchID != uB {
		t.Errorf("urutan salah (ingin A lalu B): %+v", allocs)
	}
}

func TestAllocateOutValidasi(t *testing.T) {
	one := []Batch{{ID: uA, ReceivedAt: t0, UnitCost: d("1"), Remaining: d("1")}}
	if _, _, err := AllocateOut(one, decimal.Zero); err == nil {
		t.Error("qty 0 harus error")
	}
	if _, _, err := AllocateOut(one, d("-1")); err == nil {
		t.Error("qty negatif harus error")
	}
	negBatch := []Batch{{ID: uA, ReceivedAt: t0, UnitCost: d("1"), Remaining: d("-1")}}
	if _, _, err := AllocateOut(negBatch, d("1")); err == nil {
		t.Error("batch sisa negatif harus error")
	}
}

func TestSettleDeficitsUrutTertuaDulu(t *testing.T) {
	// Defisit dari dua nota berbeda; yang tertua dilunasi dulu, urutan terjadi_lalu_id.
	deficits := []Deficit{
		{ID: uB, OccurredAt: t0.Add(time.Hour), Qty: d("3")},
		{ID: uA, OccurredAt: t0, Qty: d("2")},
	}
	incoming := Batch{ID: uC, ReceivedAt: t0, UnitCost: d("50"), Remaining: d("3")}

	settled, leftover := SettleDeficits(incoming, deficits)
	want := map[uuid.UUID]decimal.Decimal{uA: d("2"), uB: d("1")}
	if len(settled) != 2 {
		t.Fatalf("harus melunasi 2 defisit, dapat %+v", settled)
	}
	if settled[0].DeficitID != uA || !settled[0].Qty.Equal(d("2")) {
		t.Errorf("yang pertama dilunasi harus defisit tertua (uA, 2): %+v", settled[0])
	}
	got := map[uuid.UUID]decimal.Decimal{}
	for _, s := range settled {
		got[s.DeficitID] = got[s.DeficitID].Add(s.Qty)
	}
	for id, q := range want {
		if !got[id].Equal(q) {
			t.Errorf("pelunasan %s = %s, ingin %s", id, got[id], q)
		}
	}
	if !leftover.IsZero() {
		t.Errorf("sisa batch = %s, ingin 0 (3 cukup untuk 2+1)", leftover)
	}
}

func TestSettleDeficitsSisaBatch(t *testing.T) {
	deficits := []Deficit{{ID: uA, OccurredAt: t0, Qty: d("2")}}
	incoming := Batch{ID: uB, ReceivedAt: t0, UnitCost: d("10"), Remaining: d("5")}
	settled, leftover := SettleDeficits(incoming, deficits)
	if !settled[0].Qty.Equal(d("2")) || !leftover.Equal(d("3")) {
		t.Errorf("ingin lunasi 2 sisa 3, dapat lunasi=%s sisa=%s", settled[0].Qty, leftover)
	}

	// Tanpa defisit: semua tetap di batch.
	if _, leftover := SettleDeficits(incoming, nil); !leftover.Equal(d("5")) {
		t.Errorf("tanpa defisit sisa harus 5, dapat %s", leftover)
	}
}

func TestSettleDeficitsTieOccurredAt(t *testing.T) {
	deficits := []Deficit{
		{ID: uB, OccurredAt: t0, Qty: d("1")},
		{ID: uA, OccurredAt: t0, Qty: d("1")},
	}
	incoming := Batch{ID: uC, ReceivedAt: t0, UnitCost: d("1"), Remaining: d("1")}
	settled, _ := SettleDeficits(incoming, deficits)
	if settled[0].DeficitID != uA {
		t.Errorf("terjadi sama: ID kecil dulu (uA), dapat %s", settled[0].DeficitID)
	}
}

func TestPlanReturnDefisitPenuh(t *testing.T) {
	// Baris hanya defisit (tidak ada batch): retur mengurangi defisit.
	r, err := PlanReturn(nil, d("5"), d("3"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.DeficitReduction.Equal(d("3")) || len(r.Batches) != 0 {
		t.Errorf("ingin kurangi defisit 3 tanpa batch, dapat %+v", r)
	}
}

func TestPlanReturnCampuran(t *testing.T) {
	// Defisit 2 + alokasi [uA:3, uB:2]; retur 5 -> kurangi defisit 2, sisa 3 dari
	// alokasi terakhir (uB dulu).
	allocs := []Allocation{
		{BatchID: uA, Qty: d("3"), UnitCost: d("10")},
		{BatchID: uB, Qty: d("2"), UnitCost: d("20")},
	}
	r, err := PlanReturn(allocs, d("2"), d("5"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.DeficitReduction.Equal(d("2")) {
		t.Errorf("pengurangan defisit = %s, ingin 2", r.DeficitReduction)
	}
	mu := map[uuid.UUID]decimal.Decimal{}
	for _, a := range r.Batches {
		mu[a.BatchID] = mu[a.BatchID].Add(a.Qty)
	}
	if !mu[uB].Equal(d("2")) || !mu[uA].Equal(d("1")) {
		t.Errorf("kembali ke batch salah: %+v", mu)
	}
}

func TestPlanReturnTanpaDefisit(t *testing.T) {
	allocs := []Allocation{
		{BatchID: uA, Qty: d("3"), UnitCost: d("10")},
		{BatchID: uB, Qty: d("2"), UnitCost: d("20")},
	}
	r, err := PlanReturn(allocs, decimal.Zero, d("4"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.DeficitReduction.IsZero() {
		t.Errorf("tidak ada defisit, pengurangan harus 0, dapat %s", r.DeficitReduction)
	}
	mu := map[uuid.UUID]decimal.Decimal{}
	for _, a := range r.Batches {
		mu[a.BatchID] = mu[a.BatchID].Add(a.Qty)
	}
	if !mu[uB].Equal(d("2")) || !mu[uA].Equal(d("2")) {
		t.Errorf("kembali ke batch salah: %+v", mu)
	}
}

func TestPlanReturnValidasi(t *testing.T) {
	allocs := []Allocation{{BatchID: uA, Qty: d("3"), UnitCost: d("1")}}
	if _, err := PlanReturn(allocs, decimal.Zero, d("4")); err == nil {
		t.Error("retur melebihi sisa baris harus error")
	}
	if _, err := PlanReturn(allocs, decimal.Zero, decimal.Zero); err == nil {
		t.Error("retur qty 0 harus error")
	}
}

func TestExpandCompoundDuaBahanSalahSatuDefisit(t *testing.T) {
	// Racikan 1 unit butuh bahan uA 2 dan uB 1,5. qtyBase 3 -> uA 6, uB 4,5.
	// Stok: uA cukup, uB kurang -> ada defisit di uB.
	demands, err := ExpandCompound(d("3"), []Component{
		{ID: uA, Qty: d("2")},
		{ID: uB, Qty: d("1.5")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(demands) != 2 || !demands[0].Qty.Equal(d("6")) || !demands[1].Qty.Equal(d("4.5")) {
		t.Errorf("ekspansi salah: %+v", demands)
	}
	stokA := []Batch{{ID: uA, ReceivedAt: t0, UnitCost: d("1000"), Remaining: d("6")}}
	stokB := []Batch{{ID: uB, ReceivedAt: t0, UnitCost: d("2000"), Remaining: d("2.5")}}
	_, defA, _ := AllocateOut(stokA, demands[0].Qty)
	_, defB, _ := AllocateOut(stokB, demands[1].Qty)
	if !defA.IsZero() {
		t.Errorf("bahan uA tidak boleh defisit, dapat %s", defA)
	}
	if !defB.Equal(d("2")) {
		t.Errorf("bahan uB harus defisit 2, dapat %s", defB)
	}
}

func TestExpandCompoundValidasi(t *testing.T) {
	if _, err := ExpandCompound(decimal.Zero, []Component{{ID: uA, Qty: d("1")}}); err == nil {
		t.Error("qtyBase 0 harus error")
	}
	if _, err := ExpandCompound(d("1"), nil); err == nil {
		t.Error("racikan tanpa komposisi harus error")
	}
	if _, err := ExpandCompound(d("1"), []Component{{ID: uA, Qty: decimal.Zero}}); err == nil {
		t.Error("komposisi qty 0 harus error")
	}
}

func TestLineCOGS(t *testing.T) {
	allocs := []Allocation{
		{BatchID: uA, Qty: d("3"), UnitCost: d("1000")},
		{BatchID: uB, Qty: d("2"), UnitCost: d("1500")},
	}
	// Tanpa defisit: HPP = 3x1000 + 2x1500 = 6000.
	cogs, prov := LineCOGS(allocs, decimal.Zero, d("999"))
	if !cogs.Equal(d("6000")) || prov {
		t.Errorf("ingin cogs 6000 non-provisional, dapat %s prov=%v", cogs, prov)
	}
	// Dengan defisit 1 @ biaya sementara 800: HPP = 6000 + 1x800 = 6800.
	cogs, prov = LineCOGS(allocs, d("1"), d("800"))
	if !cogs.Equal(d("6800")) || !prov {
		t.Errorf("ingin cogs 6800 provisional, dapat %s prov=%v", cogs, prov)
	}
}

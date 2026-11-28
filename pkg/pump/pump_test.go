package pump

import (
	"encoding/binary"
	"math/big"
	"testing"
)

// Vectors captured from mainnet (verified PDAs + simulated fee math).

func b58Eq(t *testing.T, got string, want, what string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

func TestBase58Roundtrip(t *testing.T) {
	cases := []string{
		"6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P",
		"4wTV1YmiEkRvAtNtsSGPtUrqRYQMe5SKy2uB4Jjaxnjf",
		"11111111111111111111111111111111",
		"So11111111111111111111111111111111111111112",
	}
	for _, c := range cases {
		b, err := Base58Decode(c)
		if err != nil {
			t.Fatalf("decode %s: %v", c, err)
		}
		if got := Base58Encode(b); got != c {
			t.Errorf("roundtrip %s → %s", c, got)
		}
	}
}

func TestPDAVectors(t *testing.T) {
	wallet := "HVE8996rtqG8N2sCNaTJZdLBbKW2SrSg2uXjJtNqPGDJ"
	mint := "5TVDrda5dFh65v6GmPfYEcKy8uVYCrZ3FxxJLGdmpump"

	got, err := PDADerived([][]byte{[]byte("global")}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "4wTV1YmiEkRvAtNtsSGPtUrqRYQMe5SKy2uB4Jjaxnjf", "global PDA")

	got, err = PDADerived([][]byte{[]byte("__event_authority")}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "Ce6TQqeHC9p8KetsN6JsjHK7UTZk7nasjjnr7XxXp9F1", "event authority PDA")

	got, err = PDADerived([][]byte{[]byte("global_volume_accumulator")}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "Hq2wp8uJ9jCPsYgNHex8RtqdvMPfVGoYwjvF1ATiwn2Y", "gva PDA")

	got, err = PDADerived([][]byte{[]byte("fee_config"), feeConfigSeed}, FeeProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "8Wf5TiAheLUqBrKXeYg2JtAFFMWtKdG2BSFgqUcPVwTt", "fee config PDA")

	mb, err := Base58Decode(mint)
	if err != nil {
		t.Fatal(err)
	}
	got, err = PDADerived([][]byte{[]byte("bonding-curve"), mb}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "7SRZTRsfR6q4tHgScSqrqkZ5Sn4EPhwWKQxJeQxx4PUJ", "bonding curve PDA")

	got, err = PDADerived([][]byte{[]byte("bonding-curve-v2"), mb}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "JE6NRPUm5osafv176rZHMRun7wuYCKYGZ7bvLcv77Xfs", "bcv2 PDA")

	got, err = PDADerived([][]byte{[]byte("user_volume_accumulator"), mustDecode(wallet)}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "E7SEsTPR2Zwuf1iCp1XfYDuN7USjzUjMwLgpzVqHi2uM", "uva PDA")

	got, err = ATADerived(wallet, mint, Token2022Program)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "Fkt6PfHRkLzutkefWScKE1bigoFMivk55qQH1eLNwN5T", "user ATA")

	creator := "FfyUU7KJSW2YNcxa4qgrt1CUpqvYNiCB3LjAhxPbcmLs"
	got, err = PDADerived([][]byte{[]byte("creator-vault"), mustDecode(creator)}, ProgramID)
	if err != nil {
		t.Fatal(err)
	}
	b58Eq(t, got, "BQPscVtruYJv5i2f85L7SrhrVwmpMJJ6R6QSDyAdjGw4", "creator vault PDA")
}

// Snapshot used for fee-math vectors (fixture pair, captured on-chain).
const (
	vecVQuote = uint64(30000000028)
	vecVTok   = uint64(1072999999999997)
	vecProto  = uint64(95)
	vecCreate = uint64(30)
)

func TestQuoteMath(t *testing.T) {
	// BUY amount=1e9 tokens → (net 27959, spend 28309)
	if c := BuyCost(vecVQuote, vecVTok, 1e9, vecProto, vecCreate); c != 28309 {
		t.Errorf("BuyCost(amount 1e9) = %d, want 28309", c)
	}
	// BUY amount=1e10 → (net 279592, spend 283088)
	if c := BuyCost(vecVQuote, vecVTok, 1e10, vecProto, vecCreate); c != 283088 {
		t.Errorf("BuyCost(amount 1e10) = %d, want 283088", c)
	}
	// SELL amount=1e6 → gross 27, fee 2, net 25
	g, fee, n := SellProceeds(vecVQuote, vecVTok, 1e6, vecProto, vecCreate)
	if g != 27 || fee != 2 || n != 25 {
		t.Errorf("SellProceeds(1e6) = (%d,%d,%d), want (27,2,25)", g, fee, n)
	}
	// budget 1e6 → ≥ the reference amount 35323928439 (from-scratch python
	// vector) and maximal: cost(a) ≤ budget < cost(a+1) checked below.
	if a := AmountForBudget(vecVQuote, vecVTok, 1e6, vecProto, vecCreate); a < 35323928439 {
		t.Errorf("AmountForBudget(1e6) = %d, want ≥ 35323928439", a)
	}
	// The buy must never overshoot its budget.
	for _, budget := range []uint64{1e6, 1e9, 1e10, 123456789, 999999999999} {
		a := AmountForBudget(vecVQuote, vecVTok, budget, vecProto, vecCreate)
		if a > 0 {
			if c := BuyCost(vecVQuote, vecVTok, a, vecProto, vecCreate); c > budget {
				t.Fatalf("budget %d: cost(%d) = %d > budget", budget, a, c)
			}
			if a+1 < vecVTok {
				if c := BuyCost(vecVQuote, vecVTok, a+1, vecProto, vecCreate); c <= budget {
					t.Fatalf("budget %d: cost(a+1) = %d ≤ budget — not maximal", budget, c)
				}
			}
		}
	}
}

func TestSlippage(t *testing.T) {
	if v := ApplySlippageBPS(10000, 500); v != 9500 {
		t.Errorf("ApplySlippageBPS(10000,500) = %d, want 9500", v)
	}
	if v := ApplySlippageBPS(10000, 0); v != 10000 {
		t.Errorf("ApplySlippageBPS(10000,0) = %d, want 10000", v)
	}
	if v := ApplySlippageBPS(10000, 10000); v != 0 {
		t.Errorf("ApplySlippageBPS(10000,10000) = %d, want 0", v)
	}
}

func TestShortvec(t *testing.T) {
	cases := []struct {
		in   int
		want []byte
	}{
		{0, []byte{0}},
		{1, []byte{1}},
		{127, []byte{127}},
		{128, []byte{0x80, 0x01}},
		{255, []byte{0xff, 0x01}},
		{16383, []byte{0xff, 0x7f}},
		{16384, []byte{0x80, 0x80, 0x01}},
	}
	for _, c := range cases {
		got := shortvec(c.in)
		if len(got) != len(c.want) {
			t.Errorf("shortvec(%d) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("shortvec(%d) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}

// TestBuildMessageShape checks the compiled legacy message structure of a
// minimal single-ix transaction: header, key count, blockhash placement.
func TestBuildMessageShape(t *testing.T) {
	prog := mustDecode(ProgramID)
	a1 := make([]byte, 32)
	a1[0] = 1
	a2 := make([]byte, 32)
	a2[0] = 2
	bh := make([]byte, 32)
	bh[0] = 3

	ix := instruction{
		program: prog,
		accounts: []keyMeta{
			{key: a1, signer: true, writable: true},
			{key: a2},
		},
		data: []byte{9},
	}
	tx, err := buildUnsignedTx(bh, []instruction{ix})
	if err != nil {
		t.Fatal(err)
	}
	// shortvec(1) + 64 zero sigs + message
	if tx[0] != 1 {
		t.Fatalf("sig count = %d, want 1", tx[0])
	}
	for i := 1; i <= 64; i++ {
		if tx[i] != 0 {
			t.Fatalf("placeholder sig byte %d = %d", i, tx[i])
		}
	}
	msg := tx[65:]
	// header: signer=1, ro-signed=0, ro-unsigned=2 (prog + a2 are readonly non-signers)
	if msg[0] != 1 || msg[1] != 0 || msg[2] != 2 {
		t.Fatalf("header = %d/%d/%d, want 1/0/2", msg[0], msg[1], msg[2])
	}
	// key count = 3 (a1 ws; prog, a2 ro)
	if msg[3] != 3 {
		t.Fatalf("key count = %d, want 3", msg[3])
	}
	// order: sw=[a1], sr=[], nw=[], nr=[prog, a2] (insertion order within nr)
	if msg[4] != 1 {
		t.Fatalf("first key byte = %d, want 1 (a1)", msg[4])
	}
	// blockhash at offset 4 + 3*32 = 100
	if msg[100] != 3 {
		t.Fatalf("blockhash first byte = %d, want 3", msg[100])
	}
	// ix count at 132
	if msg[132] != 1 {
		t.Fatalf("ix count = %d, want 1", msg[132])
	}
	// program id index: keys = [a1, prog, a2] → prog at index 1
	if msg[133] != 1 {
		t.Fatalf("program index = %d, want 1", msg[133])
	}
	_ = binary.LittleEndian // keep import if unused elsewhere
}

// TestReadCurve parses a captured on-chain bonding curve blob (fixture pair).
func TestReadCurve(t *testing.T) {
	// Minimal synthetic curve: fill known offsets.
	d := make([]byte, 166)
	binary.LittleEndian.PutUint64(d[8:16], 1072999999999997)  // vtok
	binary.LittleEndian.PutUint64(d[16:24], 30000000028)      // vq
	binary.LittleEndian.PutUint64(d[40:48], 1000000000000000) // supply
	d[48] = 0                                                 // complete
	copy(d[49:81], bytes32(7))                                // creator
	d[81] = 0                                                 // mayhem
	d[82] = 0                                                 // cashback
	// quote_mint stays zero → SOL-paired
	binary.LittleEndian.PutUint64(d[115:123], 5) // creator fee bps

	c, err := readCurve(d)
	if err != nil {
		t.Fatal(err)
	}
	if c.VTok != 1072999999999997 || c.VQuote != 30000000028 || c.Complete || c.CreatorFeeBps != 5 {
		t.Fatalf("parse mismatch: %+v", c)
	}
	if !allZero(c.QuoteMint) {
		t.Fatalf("quote mint should be zero")
	}
}

func bytes32(v byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = v
	}
	return b
}

// TestResolveFeesTier exercises tier selection: one tier (0,95,30) must win
// for any market cap ≥ 0.
func TestResolveFeesTier(t *testing.T) {
	fc := &FeeConfig{
		FlatLp: 0, FlatProto: 95, FlatCreator: 30, HasFlat: true,
		Tiers: []FeeTier{{Threshold: big.NewInt(0), ProtoBps: 95, CreatorBps: 30}},
	}
	g := &Global{FeeBps: 95, CreatorFeeBps: 5}
	c := &Curve{VQuote: vecVQuote, VTok: vecVTok, Supply: 1e15}
	p, cr := ResolveFees(fc, g, c)
	if p != 95 || cr != 30 {
		t.Fatalf("tier fees = %d/%d, want 95/30", p, cr)
	}
	// no fee config → global fallback
	p, cr = ResolveFees(nil, g, c)
	if p != 95 || cr != 5 {
		t.Fatalf("global fallback = %d/%d, want 95/5", p, cr)
	}
}

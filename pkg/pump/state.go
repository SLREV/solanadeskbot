package pump

import (
	"fmt"
	"math/big"
	"strconv"
)

// FeeTier mirrors pump_fees::FeeTier.
type FeeTier struct {
	Threshold  *big.Int // u128, market-cap threshold (lamports)
	LpBps      uint64
	ProtoBps   uint64
	CreatorBps uint64
}

// FeeConfig mirrors pump_fees::FeeConfig (PDA pfee…/["fee_config", const32]).
type FeeConfig struct {
	Tiers       []FeeTier
	FlatLp      uint64
	FlatProto   uint64
	FlatCreator uint64
	HasFlat     bool
}

// Global mirrors the pump program's Global singleton.
type Global struct {
	FeeRecipient  [32]byte
	Reserved      [32]byte
	Buyback0      [32]byte
	FeeBps        uint64
	CreatorFeeBps uint64
}

// Curve mirrors pump::BondingCurve (data len 166).
type Curve struct {
	VTok          uint64 // @8   virtual token reserves
	VQuote        uint64 // @16  virtual sol reserves (lamports)
	RTok          uint64 // @24
	RQuote        uint64 // @32
	Supply        uint64 // @40
	Complete      bool   // @48  migrated → legacy buy disabled
	Creator       []byte // @49..81
	Mayhem        uint8  // @81
	Cashback      uint8  // @82
	QuoteMint     []byte // @83..115 (all-zero = SOL-paired)
	CreatorFeeBps uint64 // @115..123
}

// TokenAccountAmount reads the `amount` field (@64) of a spl/t22 token account.
func TokenAccountAmount(data []byte) (uint64, error) {
	if len(data) < 72 {
		return 0, fmt.Errorf("token account terlalu pendek: %d", len(data))
	}
	return leU64(data[64:72]), nil
}

func leU64(b []byte) uint64 {
	var v uint64
	for i := 7; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

func leU32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func leU128(b []byte) *big.Int {
	// little-endian 16 bytes
	be := make([]byte, 16)
	for i := 0; i < 16; i++ {
		be[i] = b[15-i]
	}
	return new(big.Int).SetBytes(be)
}

func readCurve(d []byte) (*Curve, error) {
	if len(d) < 166 {
		return nil, fmt.Errorf("bonding curve terlalu pendek: %d", len(d))
	}
	c := &Curve{
		VTok:          leU64(d[8:16]),
		VQuote:        leU64(d[16:24]),
		RTok:          leU64(d[24:32]),
		RQuote:        leU64(d[32:40]),
		Supply:        leU64(d[40:48]),
		Complete:      d[48] != 0,
		Creator:       d[49:81],
		Mayhem:        d[81],
		Cashback:      d[82],
		QuoteMint:     d[83:115],
		CreatorFeeBps: leU64(d[115:123]),
	}
	return c, nil
}

// readGlobal parses the Global singleton (fee offsets verified on-chain).
func readGlobal(d []byte) (*Global, error) {
	if len(d) < 773 {
		return nil, fmt.Errorf("global terlalu pendek: %d", len(d))
	}
	g := &Global{}
	copy(g.FeeRecipient[:], d[41:73])
	copy(g.Reserved[:], d[483:515])
	copy(g.Buyback0[:], d[741:773])
	g.FeeBps = leU64(d[105:113])
	g.CreatorFeeBps = leU64(d[154:162])
	return g, nil
}

// readFeeConfig parses pump_fees::FeeConfig.
// layout: disc8 | bump1 | admin32 | flat{lp,proto,creator} u64×3 | tiers: u32 count | FeeTier{u128 thresh, u64 lp, proto, creator}
func readFeeConfig(d []byte) (*FeeConfig, error) {
	if len(d) < 65 {
		return nil, fmt.Errorf("fee config terlalu pendek: %d", len(d))
	}
	fc := &FeeConfig{
		FlatLp:      leU64(d[41:49]),
		FlatProto:   leU64(d[49:57]),
		FlatCreator: leU64(d[57:65]),
		HasFlat:     true,
	}
	if len(d) < 69 {
		return fc, nil // no tiers
	}
	count := leU32(d[65:69])
	if count > 64 {
		return fc, fmt.Errorf("fee tier tidak masuk akal: %d", count)
	}
	off := 69
	for i := uint32(0); i < count; i++ {
		if off+40 > len(d) {
			return fc, fmt.Errorf("fee tier ke-%d terpotong", i)
		}
		fc.Tiers = append(fc.Tiers, FeeTier{
			Threshold:  leU128(d[off : off+16]),
			LpBps:      leU64(d[off+16 : off+24]),
			ProtoBps:   leU64(d[off+24 : off+32]),
			CreatorBps: leU64(d[off+32 : off+40]),
		})
		off += 40
	}
	return fc, nil
}

// ResolveFees picks (protocol_bps, creator_bps) via FeeTier selection:
// marketCap = vq·supply/vtok (lamports, u128 math); mc < first tier's
// threshold → first tier, else the highest tier whose threshold ≤ mc.
// Falls back to flat fees, then to Global scalars when FeeConfig is absent.
func ResolveFees(fc *FeeConfig, g *Global, curve *Curve) (proto, creator uint64) {
	if fc != nil && len(fc.Tiers) > 0 {
		mc := new(big.Int).Mul(new(big.Int).SetUint64(curve.VQuote), new(big.Int).SetUint64(curve.Supply))
		mc.Div(mc, new(big.Int).SetUint64(curve.VTok))
		tier := fc.Tiers[0]
		if mc.Cmp(fc.Tiers[0].Threshold) >= 0 {
			for _, t := range fc.Tiers {
				if t.Threshold != nil && mc.Cmp(t.Threshold) >= 0 {
					tier = t
				}
			}
		}
		return tier.ProtoBps, tier.CreatorBps
	}
	if fc != nil && fc.HasFlat {
		return fc.FlatProto, fc.FlatCreator
	}
	if g != nil {
		return g.FeeBps, g.CreatorFeeBps
	}
	return 95, 30
}

// strconv imported for potential debugging helpers; keep linter happy.
var _ = strconv.Itoa

package pump

import "math/big"

// AMM formulas (constant product virtual reserves), all verified against
// mainnet simulations:
//
//	BUY   net     = floor(amount·vq / (vtok − amount))
//	      spend   = net + ceil(net·proto/1e4) + ceil(net·creator/1e4)
//	SELL  gross   = floor(amount·vq / (vtok + amount))
//	      fee     = ceil(gross·proto/1e4) + ceil(gross·creator/1e4)
//	      net_out = gross − fee
//
// FeeConfig tier (0, 95, 30) = 125 bps both legs — matches on-chain deltas
// (buy 1e10 → spend 283,272 = predicted; sell → exact fee split).

func ceilDiv(n, d uint64) uint64 {
	if n == 0 {
		return 0
	}
	return (n + d - 1) / d
}

// FeeAmount returns ceil(amount·bps/10000) for each fee component.
func FeeAmount(amount, protoBps, creatorBps uint64) (protoFee, creatorFee uint64) {
	return ceilDiv(amount*protoBps, 10000), ceilDiv(amount*creatorBps, 10000)
}

// costOverflow is the net-lamports threshold above which any cost exceeds any
// realistic budget (also keeps n·bps inside uint64: 2^48 · 10^4 < 2^64).
const costOverflow = uint64(1) << 48

// BuyCost returns the lamports spend required to buy `amount` tokens, given
// (proto, creator) fee bps. spend = net + protocol fee + creator fee.
// Returns MaxUint64 when the cost is unrepresentable (amount ≥ vtok).
func BuyCost(vq, vtok, amount, protoBps, creatorBps uint64) uint64 {
	if amount == 0 {
		return 0
	}
	if amount >= vtok {
		return maxU64
	}
	// net = floor(amount·vq/(vtok−amount)) — u128 math
	net := new(big.Int).Mul(new(big.Int).SetUint64(amount), new(big.Int).SetUint64(vq))
	net.Div(net, new(big.Int).Sub(new(big.Int).SetUint64(vtok), new(big.Int).SetUint64(amount)))
	if !net.IsUint64() || net.Uint64() > costOverflow {
		return maxU64
	}
	n := net.Uint64()
	pf, cf := FeeAmount(n, protoBps, creatorBps)
	return n + pf + cf
}

// AmountForBudget returns the largest token amount whose total cost
// (BuyCost, incl. fees) fits within `budget` lamports. Binary search over the
// monotone cost function: ~50 iterations, exact, no rounding pitfalls.
func AmountForBudget(vq, vtok, budget, protoBps, creatorBps uint64) uint64 {
	if budget == 0 || vq == 0 || vtok == 0 || vtok < 2 {
		return 0
	}
	lo, hi := uint64(0), vtok-1
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if BuyCost(vq, vtok, mid, protoBps, creatorBps) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// SellProceeds returns (gross, fee, net) for selling `amount` tokens.
func SellProceeds(vq, vtok, amount, protoBps, creatorBps uint64) (gross, fee, net uint64) {
	if amount == 0 {
		return 0, 0, 0
	}
	g := new(big.Int).Mul(new(big.Int).SetUint64(amount), new(big.Int).SetUint64(vq))
	g.Div(g, new(big.Int).Add(new(big.Int).SetUint64(vtok), new(big.Int).SetUint64(amount)))
	gross = g.Uint64()
	pf, cf := FeeAmount(gross, protoBps, creatorBps)
	fee = pf + cf
	if fee > gross {
		return gross, fee, 0
	}
	return gross, fee, gross - fee
}

// ApplySlippageBPS lowers a value by slippage bps: v·(10000−bps)/10000.
func ApplySlippageBPS(v uint64, bps int) uint64 {
	if bps < 0 {
		bps = 0
	}
	if bps >= 10000 {
		return 0
	}
	return v * uint64(10000-bps) / 10000
}

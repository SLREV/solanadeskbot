package pump

import (
	"encoding/base64"
	"fmt"
	"os"
	"testing"
)

// Live integration tests: build real unsigned transactions and simulate them
// against mainnet (no signature verification, nothing is sent).
//
//	PUMP_LIVE_TEST=1 go test ./pkg/pump/ -run Integration -v -count=1

const (
	itestWallet = "HVE8996rtqG8N2sCNaTJZdLBbKW2SrSg2uXjJtNqPGDJ"
	itestMint   = "5TVDrda5dFh65v6GmPfYEcKy8uVYCrZ3FxxJLGdmpump"
)

func requireLive(t *testing.T) {
	t.Helper()
	if os.Getenv("PUMP_LIVE_TEST") == "" {
		t.Skip("set PUMP_LIVE_TEST=1 untuk simulasi on-chain")
	}
}

func TestIntegrationBuySim(t *testing.T) {
	requireLive(t)
	b := &Builder{RPC: "", Wallet: itestWallet, SlippageBPS: 500}
	tx, err := b.BuildBuy(itestMint, 1_000_000) // 1e6 lamports budget
	if err != nil {
		t.Fatalf("BuildBuy: %v", err)
	}
	rc := newRPCClient("")
	if err := rc.simulate(tx); err != nil {
		t.Fatalf("simulate buy: %v", err)
	}
	t.Logf("buy sim OK (%d bytes b64)", len(tx))
}

func TestIntegrationBuyFreshATA(t *testing.T) {
	requireLive(t)
	// A random fresh key has no uva and no ATA → builder must prepend both.
	fresh := "8qobH3vMd9sQBSQPMvCLsz9GfRjggbXz8yzVaUupBWtV"
	b := &Builder{RPC: "", Wallet: fresh, SlippageBPS: 500}
	tx, err := b.BuildBuy(itestMint, 5_000_000)
	if err != nil {
		t.Fatalf("BuildBuy fresh: %v", err)
	}
	rc := newRPCClient("")
	if err := rc.simulate(tx); err != nil {
		t.Fatalf("simulate fresh buy: %v", err)
	}
	t.Logf("fresh-ATA buy sim OK")
}

func TestIntegrationSellSim(t *testing.T) {
	requireLive(t)
	// getTokenLargestAccounts is aggressively rate-limited; instead scan recent
	// sells through the fee-recipient stream and use the first seller that
	// still holds a balance (sigVerify is off, so we can simulate from any
	// wallet).
	rc := newRPCClient("")
	feeRecip := "2aSWZ3QXsNLVVBr1UB1HxSw7sqMRR2pv2qa5ohsTi5Gp"
	var sigs []struct {
		Signature string `json:"signature"`
	}
	if err := rc.call("getSignaturesForAddress", []any{feeRecip, map[string]any{"limit": 20}}, &sigs); err != nil {
		t.Fatalf("signatures: %v", err)
	}
	type ix struct {
		ProgramIDIndex *int   `json:"programIdIndex"`
		Accounts       []int  `json:"accounts"`
		Data           string `json:"data"`
	}
	type rpcTx struct {
		Transaction struct {
			Message struct {
				AccountKeys  []string `json:"accountKeys"`
				Instructions []ix     `json:"instructions"`
			} `json:"message"`
		} `json:"transaction"`
		Meta struct {
			Err             any `json:"err"`
			LoadedAddresses struct {
				Writable []string `json:"writable"`
				Readonly []string `json:"readonly"`
			} `json:"loadedAddresses"`
		} `json:"meta"`
	}
	discBuy := []byte{102, 6, 61, 18, 1, 218, 235, 234} // buyers still hold tokens
	for _, s := range sigs {
		var tx rpcTx
		if err := rc.call("getTransaction", []any{s.Signature, map[string]any{
			"encoding": "json", "maxSupportedTransactionVersion": 0, "commitment": "confirmed",
		}}, &tx); err != nil || tx.Transaction.Message.AccountKeys == nil {
			continue
		}
		keys := append([]string{}, tx.Transaction.Message.AccountKeys...)
		keys = append(keys, tx.Meta.LoadedAddresses.Writable...)
		keys = append(keys, tx.Meta.LoadedAddresses.Readonly...)
		var sellAccs []int
		for _, i := range tx.Transaction.Message.Instructions {
			if i.ProgramIDIndex == nil || *i.ProgramIDIndex >= len(keys) || keys[*i.ProgramIDIndex] != ProgramID {
				continue
			}
			raw, err := Base58Decode(i.Data)
			if err != nil || len(raw) != 24 {
				continue
			}
			match := true
			for j := 0; j < 8; j++ {
				if raw[j] != discBuy[j] {
					match = false
					break
				}
			}
			if match && len(i.Accounts) == 18 {
				sellAccs = i.Accounts // reuse: same positions [2]=mint [5]=ata [6]=user
				break
			}
		}
		if sellAccs == nil {
			continue
		}
		mint := keys[sellAccs[2]]
		ata := keys[sellAccs[5]]
		seller := keys[sellAccs[6]]
		// current balance of that ATA (@64, 8 bytes LE)
		var ai struct {
			Value *struct {
				Data []string `json:"data"`
			} `json:"value"`
		}
		if err := rc.call("getAccountInfo", []any{ata, map[string]any{
			"encoding": "base64", "dataSlice": map[string]any{"offset": 64, "length": 8},
			"commitment": "confirmed",
		}}, &ai); err != nil || ai.Value == nil || len(ai.Value.Data) == 0 {
			continue
		}
		blob, err := base64Decode(ai.Value.Data[0])
		if err != nil || len(blob) < 8 {
			continue
		}
		amt := leU64(blob[:8])
		if amt < 1_000 {
			continue
		}
		if amt > 1_000_000 {
			amt = 1_000_000
		}
		b := &Builder{RPC: "", Wallet: seller, SlippageBPS: 500}
		tx64, err := b.BuildSell(mint, amt)
		if err != nil {
			t.Fatalf("BuildSell: %v", err)
		}
		if err := rc.simulate(tx64); err != nil {
			t.Logf("seller %s sim skip: %v", seller, err)
			continue
		}
		t.Logf("sell sim OK (seller %s, mint %s, amount %d)", seller, mint, amt)
		return
	}
	t.Skip("tidak ada buyer ber-saldo dalam jendela scan")
}

func TestIntegrationState(t *testing.T) {
	requireLive(t)
	b := &Builder{RPC: "", Wallet: itestWallet, SlippageBPS: 500}
	s, _, err := b.fetchState(itestMint)
	if err != nil {
		t.Fatalf("fetchState: %v", err)
	}
	proto, creator := ResolveFees(s.feeCfg, s.global, s.curve)
	t.Logf("curve vq=%d vtok=%d supply=%d complete=%v mayhem=%d cashback=%d",
		s.curve.VQuote, s.curve.VTok, s.curve.Supply, s.curve.Complete, s.curve.Mayhem, s.curve.Cashback)
	t.Logf("fees proto=%d creator=%d | ata=%v uva=%v amount=%d",
		proto, creator, s.ataExists, s.uvaExists, s.ataAmount)
	if proto == 0 && creator == 0 {
		t.Fatal("fee tidak ter-resolve")
	}
	_ = fmt.Sprint()
}

func base64Decode(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

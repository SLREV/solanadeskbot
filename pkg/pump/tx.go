package pump

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// JSON-RPC client with endpoint rotation (publicnode 403s intermittently).
// ---------------------------------------------------------------------------

var fallbackRPCs = []string{
	"https://api.mainnet-beta.solana.com",
	"https://solana-rpc.publicnode.com",
}

type rpcClient struct {
	urls []string
	hc   *http.Client
}

func newRPCClient(primary string) *rpcClient {
	urls := make([]string, 0, 3)
	seen := map[string]bool{}
	for _, u := range append([]string{primary}, fallbackRPCs...) {
		if u != "" && !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return &rpcClient{urls: urls, hc: &http.Client{Timeout: 25 * time.Second}}
}

func (c *rpcClient) call(method string, params any, result any) error {
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	var lastErr error
	total := len(c.urls) * 2
	for attempt := 0; attempt < total; attempt++ {
		if attempt > 0 && lastErr != nil {
			// Back off between failed attempts (publicnode/mainnet 429 a lot).
			time.Sleep(time.Duration(attempt) * 700 * time.Millisecond)
		}
		u := c.urls[attempt%len(c.urls)]
		req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Mozilla/5.0")
		resp, err := c.hc.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != 200 {
			lastErr = fmt.Errorf("%s HTTP %d", u, resp.StatusCode)
			continue
		}
		var env struct {
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			lastErr = err
			continue
		}
		if env.Error != nil {
			// The endpoint answered: a real JSON-RPC error — do not rotate.
			return fmt.Errorf("rpc %s: %s", method, env.Error.Message)
		}
		return json.Unmarshal(env.Result, result)
	}
	return fmt.Errorf("rpc %s: semua endpoint gagal (%v)", method, lastErr)
}

func (c *rpcClient) getMultipleAccounts(addrs []string) ([][]byte, []string, error) {
	var res struct {
		Value []*struct {
			Data  []string `json:"data"`
			Owner string   `json:"owner"`
		} `json:"value"`
	}
	err := c.call("getMultipleAccounts", []any{addrs, map[string]any{
		"encoding": "base64", "commitment": "confirmed",
	}}, &res)
	if err != nil {
		return nil, nil, err
	}
	if len(res.Value) != len(addrs) {
		return nil, nil, fmt.Errorf("getMultipleAccounts: panjang hasil %d ≠ %d", len(res.Value), len(addrs))
	}
	datas := make([][]byte, len(addrs))
	owners := make([]string, len(addrs))
	for i, v := range res.Value {
		if v == nil {
			continue
		}
		owners[i] = v.Owner
		if len(v.Data) == 0 {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(v.Data[0])
		if err != nil {
			return nil, nil, fmt.Errorf("data akun %s: %w", addrs[i], err)
		}
		datas[i] = b
	}
	return datas, owners, nil
}

func (c *rpcClient) getLatestBlockhash() ([]byte, error) {
	var res struct {
		Value struct {
			Blockhash string `json:"blockhash"`
		} `json:"value"`
	}
	if err := c.call("getLatestBlockhash", []any{map[string]any{"commitment": "confirmed"}}, &res); err != nil {
		return nil, err
	}
	if res.Value.Blockhash == "" {
		return nil, fmt.Errorf("blockhash kosong")
	}
	return Base58Decode(res.Value.Blockhash)
}

// simulate runs a preflight-style simulation (sigVerify off, fresh blockhash).
// Returns nil when the transaction executes cleanly (err == null).
func (c *rpcClient) simulate(txBase64 string) error {
	var res struct {
		Value struct {
			Err  any      `json:"err"`
			Logs []string `json:"logs"`
		} `json:"value"`
	}
	if err := c.call("simulateTransaction", []any{txBase64, map[string]any{
		"encoding": "base64", "sigVerify": false,
		"replaceRecentBlockhash": true, "commitment": "confirmed",
	}}, &res); err != nil {
		return err
	}
	if res.Value.Err != nil {
		j, _ := json.Marshal(res.Value.Err)
		logTail := res.Value.Logs
		if len(logTail) > 8 {
			logTail = logTail[len(logTail)-8:]
		}
		return fmt.Errorf("simulate gagal: %s | logs: %v", j, logTail)
	}
	return nil
}

// ---------------------------------------------------------------------------
// SOL/USD price (CoinGecko, cached 60s) — for USD budget → lamports.
// ---------------------------------------------------------------------------

var (
	priceMu      sync.Mutex
	priceVal     float64
	priceStamped time.Time
)

// SolPrice returns the current SOL/USD rate, cached for 60 seconds.
func SolPrice() (float64, error) {
	priceMu.Lock()
	defer priceMu.Unlock()
	if priceVal > 0 && time.Since(priceStamped) < 60*time.Second {
		return priceVal, nil
	}
	req, err := http.NewRequest(http.MethodGet,
		"https://api.coingecko.com/api/v3/simple/price?ids=solana&vs_currencies=usd", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, fmt.Errorf("harga SOL: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Solana struct {
			Usd float64 `json:"usd"`
		} `json:"solana"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, fmt.Errorf("harga SOL: %w", err)
	}
	if out.Solana.Usd <= 0 {
		return 0, fmt.Errorf("harga SOL tidak valid")
	}
	priceVal = out.Solana.Usd
	priceStamped = time.Now()
	return priceVal, nil
}

// ---------------------------------------------------------------------------
// Transaction assembly (legacy message; placeholder signature — the executor
// signs and sends it).
// ---------------------------------------------------------------------------

type keyMeta struct {
	key      []byte
	signer   bool
	writable bool
}

type instruction struct {
	program  []byte
	accounts []keyMeta
	data     []byte
}

func shortvec(n int) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if n == 0 {
			return out
		}
	}
}

func u64le(v uint64) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, v)
	return b
}

// buildUnsignedTx compiles instructions into a wire transaction with one
// placeholder signature: shortvec(1) + 64×0 + legacy message.
func buildUnsignedTx(blockhash []byte, ixs []instruction) ([]byte, error) {
	pos := map[string]int{}
	var keys []keyMeta
	add := func(k keyMeta) {
		s := string(k.key)
		if i, ok := pos[s]; ok {
			keys[i].signer = keys[i].signer || k.signer
			keys[i].writable = keys[i].writable || k.writable
			return
		}
		pos[s] = len(keys)
		keys = append(keys, k)
	}
	for _, ix := range ixs {
		add(keyMeta{key: ix.program})
		for _, a := range ix.accounts {
			add(a)
		}
	}
	var sw, sr, nw, nr []keyMeta
	for _, k := range keys {
		switch {
		case k.signer && k.writable:
			sw = append(sw, k)
		case k.signer:
			sr = append(sr, k)
		case k.writable:
			nw = append(nw, k)
		default:
			nr = append(nr, k)
		}
	}
	all := make([]keyMeta, 0, len(keys))
	all = append(all, sw...)
	all = append(all, sr...)
	all = append(all, nw...)
	all = append(all, nr...)
	if len(all) > 255 {
		return nil, fmt.Errorf("terlalu banyak akun: %d", len(all))
	}
	// Account indices in the message must reference the PARTITIONED order,
	// not insertion order.
	finalPos := make(map[string]int, len(all))
	for i, k := range all {
		finalPos[string(k.key)] = i
	}

	msg := []byte{byte(len(sw) + len(sr)), byte(len(sr)), byte(len(nr))}
	msg = append(msg, shortvec(len(all))...)
	for _, k := range all {
		if len(k.key) != 32 {
			return nil, fmt.Errorf("panjang pubkey %d ≠ 32", len(k.key))
		}
		msg = append(msg, k.key...)
	}
	msg = append(msg, blockhash...)

	msg = append(msg, shortvec(len(ixs))...)
	for _, ix := range ixs {
		pi, ok := finalPos[string(ix.program)]
		if !ok {
			return nil, fmt.Errorf("program tidak ada di key table")
		}
		msg = append(msg, byte(pi))
		msg = append(msg, shortvec(len(ix.accounts))...)
		for _, a := range ix.accounts {
			ai, ok := finalPos[string(a.key)]
			if !ok {
				return nil, fmt.Errorf("akun tidak ada di key table")
			}
			msg = append(msg, byte(ai))
		}
		msg = append(msg, shortvec(len(ix.data))...)
		msg = append(msg, ix.data...)
	}

	tx := append(shortvec(1), make([]byte, 64)...)
	tx = append(tx, msg...)
	return tx, nil
}

// ---------------------------------------------------------------------------
// Instruction builders (account orders verified against live simulations)
// ---------------------------------------------------------------------------

func ixInitUVA(payer, uva []byte) instruction {
	sys := mustDecode(SystemProgramID)
	ev := mustDecode(EventAuthority)
	prog := mustDecode(ProgramID)
	return instruction{
		program: prog,
		accounts: []keyMeta{
			{key: payer, signer: true, writable: true},
			{key: payer, signer: false, writable: false}, // user == payer
			{key: uva, signer: false, writable: true},
			{key: sys},
			{key: ev},
			{key: prog},
		},
		data: append([]byte{}, discInitUVA...),
	}
}

func ixCreateATA(payer, ata, owner, mint, tokenProg []byte) instruction {
	return instruction{
		program: mustDecode(ATAProgramID),
		accounts: []keyMeta{
			{key: payer, signer: true, writable: true},
			{key: ata, writable: true},
			{key: owner},
			{key: mint},
			{key: mustDecode(SystemProgramID)},
			{key: tokenProg},
		},
		data: []byte{1}, // CreateIdempotent
	}
}

// st carries every decoded address a trade instruction needs.
type st struct {
	wallet     []byte
	kTokenProg []byte
	kGlobal    []byte
	kFeeRecip  []byte
	kMint      []byte
	kCurve     []byte
	kABC       []byte
	kATA       []byte
	kSystem    []byte
	kCvault    []byte
	kEvent     []byte
	kProgram   []byte
	kGVA       []byte
	kUVA       []byte
	kFeeCfg    []byte
	kFeeProg   []byte
	kBCV2      []byte
	kBuyback   []byte
	global     *Global
	feeCfg     *FeeConfig
	curve      *Curve
	ataExists  bool
	uvaExists  bool
	ataAmount  uint64
}

func ixBuy(s *st, amount, maxSolCost uint64) instruction {
	// 18 accounts: token_program@8, creator_vault@9 (NOT reversed — that's sell).
	return instruction{
		program: s.kProgram,
		accounts: []keyMeta{
			{key: s.kGlobal},
			{key: s.kFeeRecip, writable: true},
			{key: s.kMint},
			{key: s.kCurve, writable: true},
			{key: s.kABC, writable: true},
			{key: s.kATA, writable: true},
			{key: s.wallet, signer: true, writable: true},
			{key: s.kSystem},
			{key: s.kTokenProg},
			{key: s.kCvault, writable: true},
			{key: s.kEvent},
			{key: s.kProgram},
			{key: s.kGVA},
			{key: s.kUVA, writable: true},
			{key: s.kFeeCfg},
			{key: s.kFeeProg},
			{key: s.kBCV2, writable: true},
			{key: s.kBuyback, writable: true},
		},
		data: append(append(append([]byte{}, discBuy...), u64le(amount)...), u64le(maxSolCost)...),
	}
}

func ixSell(s *st, amount, minSolOut uint64) instruction {
	// 16 accounts: creator_vault@8, token_program@9 (reversed vs buy).
	accts := []keyMeta{
		{key: s.kGlobal},
		{key: s.kFeeRecip, writable: true},
		{key: s.kMint},
		{key: s.kCurve, writable: true},
		{key: s.kABC, writable: true},
		{key: s.kATA, writable: true},
		{key: s.wallet, signer: true, writable: true},
		{key: s.kSystem},
		{key: s.kCvault, writable: true},
		{key: s.kTokenProg},
		{key: s.kEvent},
		{key: s.kProgram},
		{key: s.kFeeCfg},
		{key: s.kFeeProg},
	}
	if s.curve != nil && s.curve.Cashback == 1 {
		// cashback coin: remaining = [uva, bcv2] (lalalune/PR#796; no fixture yet)
		accts = append(accts,
			keyMeta{key: s.kUVA, writable: true},
			keyMeta{key: s.kBCV2, writable: true},
		)
	} else {
		accts = append(accts,
			keyMeta{key: s.kBCV2, writable: true},
			keyMeta{key: s.kBuyback, writable: true},
		)
	}
	return instruction{
		program:  s.kProgram,
		accounts: accts,
		data:     append(append(append([]byte{}, discSell...), u64le(amount)...), u64le(minSolOut)...),
	}
}

// ---------------------------------------------------------------------------
// State fetch
// ---------------------------------------------------------------------------

func (b *Builder) fetchState(mintB58 string) (*st, *rpcClient, error) {
	wallet, err := Base58Decode(b.Wallet)
	if err != nil || len(wallet) != 32 {
		return nil, nil, fmt.Errorf("LIVE_PUBKEY tidak valid")
	}
	mint, err := Base58Decode(mintB58)
	if err != nil || len(mint) != 32 {
		return nil, nil, fmt.Errorf("mint tidak valid: %s", mintB58)
	}
	rc := newRPCClient(b.RPC)

	prog := mustDecode(ProgramID)
	curveAddr, _, err := FindPDA([][]byte{[]byte("bonding-curve"), mint}, prog)
	if err != nil {
		return nil, nil, err
	}
	feeCfgAddr, _, err := FindPDA([][]byte{[]byte("fee_config"), feeConfigSeed}, mustDecode(FeeProgramID))
	if err != nil {
		return nil, nil, err
	}

	// One batch for everything derivable from the mint alone.
	datas, owners, err := rc.getMultipleAccounts([]string{
		mintB58, GlobalAddress, Base58Encode(feeCfgAddr), Base58Encode(curveAddr),
	})
	if err != nil {
		return nil, nil, err
	}
	if datas[0] == nil {
		return nil, nil, fmt.Errorf("mint %s tidak ada di chain", mintB58)
	}
	tokenProg := owners[0]
	if tokenProg != TokenProgramID && tokenProg != Token2022Program {
		return nil, nil, fmt.Errorf("mint bukan token SPL (owner %s)", tokenProg)
	}
	if datas[1] == nil {
		return nil, nil, fmt.Errorf("global account tidak ada")
	}
	global, err := readGlobal(datas[1])
	if err != nil {
		return nil, nil, err
	}
	var feeCfg *FeeConfig
	if datas[2] != nil {
		feeCfg, err = readFeeConfig(datas[2])
		if err != nil {
			return nil, nil, err
		}
	}
	if datas[3] == nil {
		return nil, nil, fmt.Errorf("bonding curve tidak ada (coin bukan pump.fun?)")
	}
	curve, err := readCurve(datas[3])
	if err != nil {
		return nil, nil, err
	}
	if curve.Complete {
		return nil, nil, fmt.Errorf("bonding curve sudah complete (migrated) — buy/sell legacy nonaktif")
	}
	if !allZero(curve.QuoteMint) && Base58Encode(curve.QuoteMint) != WSOLMint {
		return nil, nil, fmt.Errorf("quote mint %s bukan SOL — tidak didukung", Base58Encode(curve.QuoteMint))
	}

	tp := mustDecode(tokenProg)
	ata, err := ATADerived(b.Wallet, mintB58, tokenProg)
	if err != nil {
		return nil, nil, err
	}
	uva, err := PDADerived([][]byte{[]byte("user_volume_accumulator"), wallet}, ProgramID)
	if err != nil {
		return nil, nil, err
	}
	abc, err := ATADerived(Base58Encode(curveAddr), mintB58, tokenProg)
	if err != nil {
		return nil, nil, err
	}
	cvault, err := PDADerived([][]byte{[]byte("creator-vault"), curve.Creator}, ProgramID)
	if err != nil {
		return nil, nil, err
	}
	gva, err := PDADerived([][]byte{[]byte("global_volume_accumulator")}, ProgramID)
	if err != nil {
		return nil, nil, err
	}
	bcv2, err := PDADerived([][]byte{[]byte("bonding-curve-v2"), mint}, ProgramID)
	if err != nil {
		return nil, nil, err
	}

	// Existence checks + balance in one batch.
	extras := []string{ata, uva, bcv2, abc, cvault}
	ed, _, err := rc.getMultipleAccounts(extras)
	if err != nil {
		return nil, nil, err
	}
	s := &st{
		wallet:     wallet,
		kTokenProg: tp,
		kGlobal:    mustDecode(GlobalAddress),
		kMint:      mint,
		kCurve:     curveAddr,
		kSystem:    mustDecode(SystemProgramID),
		kEvent:     mustDecode(EventAuthority),
		kProgram:   prog,
		kFeeProg:   mustDecode(FeeProgramID),
		kFeeCfg:    feeCfgAddr,
		global:     global,
		feeCfg:     feeCfg,
		curve:      curve,
		ataExists:  ed[0] != nil,
		uvaExists:  ed[1] != nil,
	}
	s.kATA = mustDecode(ata)
	s.kUVA = mustDecode(uva)
	s.kBCV2 = mustDecode(bcv2)
	s.kABC = mustDecode(abc)
	s.kCvault = mustDecode(cvault)
	s.kGVA = mustDecode(gva)
	// buyback from Global[741:773]; fee recipient by mayhem flag
	s.kBuyback = global.Buyback0[:]
	if curve.Mayhem == 1 {
		s.kFeeRecip = global.Reserved[:]
	} else {
		s.kFeeRecip = global.FeeRecipient[:]
	}
	// ed[2] (bcv2) may be missing: live sells reference a not-yet-created
	// bonding-curve-v2 PDA and still execute — the program inits or skips it.
	if ed[3] == nil {
		return nil, nil, fmt.Errorf("associated bonding curve tidak ada")
	}
	if ed[4] == nil {
		return nil, nil, fmt.Errorf("creator vault tidak ada")
	}
	if s.ataExists {
		amt, err := TokenAccountAmount(ed[0])
		if err != nil {
			return nil, nil, err
		}
		s.ataAmount = amt
	}
	return s, rc, nil
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return len(b) > 0
}

// ---------------------------------------------------------------------------
// High-level builders
// ---------------------------------------------------------------------------

// Builder builds unsigned pump.fun transactions for one wallet.
type Builder struct {
	RPC         string // HTTP JSON-RPC endpoint
	Wallet      string // base58 pubkey (fee payer + signer)
	SlippageBPS int    // slippage tolerance in bps (default 500)
}

// BuildBuy builds a legacy buy: `lamports` is the hard budget cap
// (max_sol_cost); the token amount is quoted from budget·(1−slippage) so an
// adverse move up to slippage still fills, but never more than `lamports`
// is ever spent. Prepends init_uva / ATA-create when missing (both verified
// idempotent/optional on-chain).
func (b *Builder) BuildBuy(mint string, lamports uint64) (string, error) {
	if lamports == 0 {
		return "", fmt.Errorf("budget 0")
	}
	s, rc, err := b.fetchState(mint)
	if err != nil {
		return "", err
	}
	proto, creator := ResolveFees(s.feeCfg, s.global, s.curve)

	slip := b.SlippageBPS
	if slip <= 0 {
		slip = 500
	}
	effBudget := ApplySlippageBPS(lamports, slip)
	amount := AmountForBudget(s.curve.VQuote, s.curve.VTok, effBudget, proto, creator)
	if amount == 0 {
		return "", fmt.Errorf("budget terlalu kecil untuk 1 token")
	}

	var ixs []instruction
	if !s.uvaExists {
		ixs = append(ixs, ixInitUVA(s.wallet, s.kUVA))
	}
	if !s.ataExists {
		ixs = append(ixs, ixCreateATA(s.wallet, s.kATA, s.wallet, s.kMint, s.kTokenProg))
	}
	ixs = append(ixs, ixBuy(s, amount, lamports)) // max_sol_cost = hard cap

	return b.finish(rc, ixs)
}

// BuildSell builds a legacy sell. amount == 0 → full ATA balance.
// min_sol_output = proceeds·(1−slippage).
func (b *Builder) BuildSell(mint string, amount uint64) (string, error) {
	s, rc, err := b.fetchState(mint)
	if err != nil {
		return "", err
	}
	if !s.ataExists || s.ataAmount == 0 {
		return "", fmt.Errorf("tidak ada saldo token untuk dijual")
	}
	if amount == 0 {
		amount = s.ataAmount
	}
	if amount > s.ataAmount {
		return "", fmt.Errorf("saldo kurang: minta %d, ada %d", amount, s.ataAmount)
	}
	proto, creator := ResolveFees(s.feeCfg, s.global, s.curve)
	_, _, net := SellProceeds(s.curve.VQuote, s.curve.VTok, amount, proto, creator)

	slip := b.SlippageBPS
	if slip <= 0 {
		slip = 500
	}
	minOut := ApplySlippageBPS(net, slip)

	var ixs []instruction
	if s.curve.Cashback == 1 && !s.uvaExists {
		ixs = append(ixs, ixInitUVA(s.wallet, s.kUVA))
	}
	ixs = append(ixs, ixSell(s, amount, minOut))

	return b.finish(rc, ixs)
}

func (b *Builder) finish(rc *rpcClient, ixs []instruction) (string, error) {
	bh, err := rc.getLatestBlockhash()
	if err != nil {
		return "", err
	}
	tx, err := buildUnsignedTx(bh, ixs)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(tx), nil
}

// MaxUint64 sentinel used by cost queries that overflow.
const maxU64 = uint64(math.MaxUint64)

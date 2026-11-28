package bot

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// LiveCred is the dashboard Settings payload (POST /api/live). Empty string
// fields mean "keep the currently configured value"; action "clear" wipes all.
type LiveCred struct {
	Action      string `json:"action"` // save | clear
	RPC         string `json:"rpc"`
	Pubkey      string `json:"pubkey"`
	SeedB64     string `json:"seed_b64"`
	KeyJSON     string `json:"key_json"` // tempelan keypair Solana CLI (array angka)
	GMGNKey     string `json:"gmgn_api_key"`
	SlippageBPS int    `json:"slippage_bps"`
}

// liveFile is the on-disk form (DataDir/live.json, mode 0600).
type liveFile struct {
	RPC         string `json:"rpc,omitempty"`
	Pubkey      string `json:"pubkey,omitempty"`
	SeedB64     string `json:"seed_b64,omitempty"`
	KeyJSON     string `json:"key_json,omitempty"`
	GMGNKey     string `json:"gmgn_api_key,omitempty"`
	SlippageBPS int    `json:"slippage_bps,omitempty"`
}

func livePaths(dataDir string) (credPath, keyPath string) {
	return filepath.Join(dataDir, "live.json"), filepath.Join(dataDir, "live.keypair.json")
}

// LoadLiveFile reads DataDir/live.json (missing file → zero value).
func LoadLiveFile(dataDir string) liveFile {
	var lf liveFile
	raw, err := os.ReadFile(func() string { p, _ := livePaths(dataDir); return p }())
	if err != nil {
		return lf
	}
	_ = json.Unmarshal(raw, &lf)
	return lf
}

// ApplyLiveFile overlays saved credentials onto cfg (file wins over env).
// Called from LoadConfig (CLI/doctor) and NewEngine (APK overrides DataDir).
func ApplyLiveFile(cfg Config) Config {
	lf := LoadLiveFile(cfg.DataDir)
	if lf.RPC != "" {
		cfg.LiveRPC = lf.RPC
	}
	if lf.Pubkey != "" {
		cfg.LivePubkey = lf.Pubkey
	}
	if lf.GMGNKey != "" {
		cfg.GMGNAPIKey = lf.GMGNKey
	}
	if lf.SlippageBPS > 0 {
		cfg.LiveSlippageBPS = lf.SlippageBPS
	}
	if lf.SeedB64 != "" {
		cfg.LiveSeedB64 = lf.SeedB64
	}
	if lf.KeyJSON != "" {
		// Materialize the pasted keypair to a private file so the existing
		// keyfile path keeps working; seed (if any) still takes precedence.
		_, keyPath := livePaths(cfg.DataDir)
		if err := writeKeyFile(keyPath, lf.KeyJSON); err == nil {
			cfg.LiveKeyfile = keyPath
			cfg.LiveSeedB64 = ""
		}
	}
	return cfg
}

func writeKeyFile(path, keyJSON string) error {
	// validate before writing
	if _, err := parseKeyJSON(keyJSON); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.TrimSpace(keyJSON)+"\n"), 0o600)
}

// parseKeyJSON accepts a Solana CLI keypair array ("[12,34,…]", 32 or 64 ints).
func parseKeyJSON(s string) ([]byte, error) {
	var arr []int
	if err := json.Unmarshal([]byte(s), &arr); err != nil {
		return nil, fmt.Errorf("keypair harus JSON array angka: %w", err)
	}
	n := len(arr)
	if n != 64 && n != 32 {
		return nil, fmt.Errorf("keypair harus 32 atau 64 angka, dapat %d", n)
	}
	seed := make([]byte, 32)
	for i := 0; i < 32; i++ {
		if arr[i] < 0 || arr[i] > 255 {
			return nil, fmt.Errorf("keypair berisi angka di luar 0–255")
		}
		seed[i] = byte(arr[i])
	}
	return seed, nil
}

// Validate checks a save payload and returns the normalized file contents.
// It never stores anything invalid; pubkey must match the provided key.
func (c LiveCred) Validate() (liveFile, error) {
	var lf liveFile
	rpc := strings.TrimSpace(c.RPC)
	if rpc == "" {
		return lf, fmt.Errorf("LIVE_RPC_ENDPOINT wajib diisi")
	}
	u, err := url.Parse(rpc)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return lf, fmt.Errorf("RPC harus URL http(s) yang valid")
	}
	pub := strings.TrimSpace(c.Pubkey)
	pubRaw, err := base58Decode(pub)
	if err != nil || len(pubRaw) != 32 {
		return lf, fmt.Errorf("LIVE_WALLET_PUBKEY harus base58 32 byte")
	}
	lf.RPC, lf.Pubkey = rpc, pub

	seedStr := strings.TrimSpace(c.SeedB64)
	keyStr := strings.TrimSpace(c.KeyJSON)
	switch {
	case seedStr != "" && keyStr != "":
		return lf, fmt.Errorf("isi seed ATAU keypair JSON — salah satu saja")
	case seedStr != "":
		seed, err := base64.StdEncoding.DecodeString(seedStr)
		if err != nil || len(seed) != 32 {
			return lf, fmt.Errorf("seed harus base6432 byte")
		}
		if !pubkeysMatch(seed, pubRaw) {
			return lf, fmt.Errorf("pubkey tidak cocok dengan seed — periksa lagi")
		}
		lf.SeedB64 = seedStr
	case keyStr != "":
		seed, err := parseKeyJSON(keyStr)
		if err != nil {
			return lf, err
		}
		if !pubkeysMatch(seed, pubRaw) {
			return lf, fmt.Errorf("pubkey tidak cocok dengan keypair — periksa lagi")
		}
		lf.KeyJSON = strings.TrimSpace(keyStr)
	default:
		// no key material in payload: keep existing (checked at apply time)
	}

	if g := strings.TrimSpace(c.GMGNKey); g != "" {
		lf.GMGNKey = g
	}
	if c.SlippageBPS < 0 || c.SlippageBPS > 10000 {
		return lf, fmt.Errorf("slippage harus0–10000 bps")
	}
	lf.SlippageBPS = c.SlippageBPS
	return lf, nil
}

func pubkeysMatch(seed []byte, wantPub []byte) bool {
	priv := ed25519.NewKeyFromSeed(seed)
	got := priv.Public().(ed25519.PublicKey)
	if len(got) != len(wantPub) {
		return false
	}
	for i := range got {
		if got[i] != wantPub[i] {
			return false
		}
	}
	return true
}

// SaveLiveFile persists credentials (0600). If keyJSON non-empty, the keypair
// is also materialized to live.keypair.json and its path is returned so the
// executor can load it.
func SaveLiveFile(dataDir string, lf liveFile) (string, error) {
	credPath, keyPath := livePaths(dataDir)
	if dataDir != "" && dataDir != "." {
		_ = os.MkdirAll(dataDir, 0o700)
	}
	if lf.KeyJSON != "" {
		if err := writeKeyFile(keyPath, lf.KeyJSON); err != nil {
			return "", err
		}
	}
	raw, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(credPath, append(raw, '\n'), 0o600); err != nil {
		return "", err
	}
	return keyPath, nil
}

// ClearLiveFile removes stored credentials and the materialized keypair.
func ClearLiveFile(dataDir string) {
	credPath, keyPath := livePaths(dataDir)
	_ = os.Remove(credPath)
	_ = os.Remove(keyPath)
}

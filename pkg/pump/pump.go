// Package pump is a native pump.fun trade builder: PDA derivation, bonding-curve
// state parsing, fee-tier resolution and legacy buy/sell transaction assembly —
// no external trade-builder service. All math and account orders were verified
// against mainnet simulations (err=null) before being ported to Go.
package pump

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// Program and singleton addresses (verified on-chain).
const (
	ProgramID        = "6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P"
	GlobalAddress    = "4wTV1YmiEkRvAtNtsSGPtUrqRYQMe5SKy2uB4Jjaxnjf"
	EventAuthority   = "Ce6TQqeHC9p8KetsN6JsjHK7UTZk7nasjjnr7XxXp9F1"
	FeeProgramID     = "pfeeUxB6jkeY1Hxd7CsFCAjcbHA9rWtchMGdZ6VojVZ"
	ATAProgramID     = "ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL"
	TokenProgramID   = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	Token2022Program = "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb"
	SystemProgramID  = "11111111111111111111111111111111"
	WSOLMint         = "So11111111111111111111111111111111111111112"
)

// Instruction discriminators (sha256 of "global:<name>").
var (
	discBuy     = []byte{102, 6, 61, 18, 1, 218, 235, 234}
	discSell    = []byte{51, 230, 133, 164, 1, 127, 131, 173}
	discInitUVA = []byte{94, 6, 202, 115, 255, 96, 232, 183}
)

// feeConfigSeed is the second seed of the fee_config PDA (32 bytes, from the IDL).
var feeConfigSeed = []byte{1, 86, 224, 246, 147, 102, 90, 207, 68, 219, 21, 104, 191, 23, 91, 170, 81, 137, 203, 151, 245, 210, 255, 59, 101, 93, 43, 182, 253, 109, 24, 176}

// ---------------------------------------------------------------------------
// base58
// ---------------------------------------------------------------------------

const b58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// Base58Encode encodes raw bytes to base58.
func Base58Encode(b []byte) string {
	zeros := 0
	for zeros < len(b) && b[zeros] == 0 {
		zeros++
	}
	n := new(big.Int).SetBytes(b)
	base := big.NewInt(58)
	mod := new(big.Int)
	var out []byte
	for n.Sign() > 0 {
		n.DivMod(n, base, mod)
		out = append(out, b58Alphabet[mod.Int64()])
	}
	for i := 0; i < zeros; i++ {
		out = append(out, '1')
	}
	// reverse
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

// Base58Decode decodes a base58 string to raw bytes.
func Base58Decode(s string) ([]byte, error) {
	zeros := 0
	for zeros < len(s) && s[zeros] == '1' {
		zeros++
	}
	n := new(big.Int)
	base := big.NewInt(58)
	for i := 0; i < len(s); i++ {
		idx := strings.IndexRune(b58Alphabet, rune(s[i]))
		if idx < 0 {
			return nil, fmt.Errorf("base58: karakter tidak valid %q", s[i])
		}
		n.Mul(n, base)
		n.Add(n, big.NewInt(int64(idx)))
	}
	body := n.Bytes()
	out := make([]byte, zeros+len(body))
	copy(out[zeros:], body)
	return out, nil
}

// ---------------------------------------------------------------------------
// PDA derivation
// ---------------------------------------------------------------------------

var (
	p25519 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	dEd    = func() *big.Int {
		d := new(big.Int).Mul(big.NewInt(-121665), new(big.Int).ModInverse(big.NewInt(121666), p25519))
		return d.Mod(d, p25519)
	}()
)

// isOnCurve mirrors Solana's is_on_curve: decompress the Edwards-Y point.
func isOnCurve(b []byte) bool {
	if len(b) != 32 {
		return false
	}
	le := make([]byte, 32)
	copy(le, b)
	le[31] &= 0x7f // clear sign bit
	// reverse to big-endian for big.Int
	be := make([]byte, 32)
	for i := 0; i < 32; i++ {
		be[i] = le[31-i]
	}
	y := new(big.Int).SetBytes(be)
	if y.Cmp(p25519) >= 0 {
		return false
	}
	y2 := new(big.Int).Mul(y, y)
	y2.Mod(y2, p25519)
	u := new(big.Int).Sub(y2, big.NewInt(1))
	u.Mod(u, p25519)
	v := new(big.Int).Mul(dEd, y2)
	v.Add(v, big.NewInt(1))
	v.Mod(v, p25519)
	if v.Sign() == 0 {
		return false
	}
	rhs := new(big.Int).Mul(u, new(big.Int).ModInverse(v, p25519))
	rhs.Mod(rhs, p25519)
	if rhs.Sign() == 0 {
		return true
	}
	legendre := new(big.Int).Exp(rhs, new(big.Int).Rsh(new(big.Int).Sub(p25519, big.NewInt(1)), 1), p25519)
	return legendre.Cmp(big.NewInt(1)) == 0
}

// FindPDA derives a program address for seeds (bump 255 → 0, first off-curve).
func FindPDA(seeds [][]byte, program []byte) ([]byte, byte, error) {
	for bump := 255; bump >= 0; bump-- {
		h := sha256.New()
		for _, s := range seeds {
			h.Write(s)
		}
		h.Write([]byte{byte(bump)})
		h.Write(program)
		h.Write([]byte("ProgramDerivedAddress"))
		d := h.Sum(nil)
		if !isOnCurve(d) {
			return d, byte(bump), nil
		}
	}
	return nil, 0, errors.New("pump: tidak menemukan PDA")
}

// PDADerived returns the base58 form of FindPDA.
func PDADerived(seeds [][]byte, program string) (string, error) {
	prog, err := Base58Decode(program)
	if err != nil {
		return "", err
	}
	d, _, err := FindPDA(seeds, prog)
	if err != nil {
		return "", err
	}
	return Base58Encode(d), nil
}

// ATADerived derives the associated token account for owner/mint/token program.
func ATADerived(owner, mint, tokenProgram string) (string, error) {
	o, err := Base58Decode(owner)
	if err != nil {
		return "", err
	}
	m, err := Base58Decode(mint)
	if err != nil {
		return "", err
	}
	tp, err := Base58Decode(tokenProgram)
	if err != nil {
		return "", err
	}
	prog, err := Base58Decode(ATAProgramID)
	if err != nil {
		return "", err
	}
	d, _, err := FindPDA([][]byte{o, tp, m}, prog)
	if err != nil {
		return "", err
	}
	return Base58Encode(d), nil
}

// mustDecode is a helper for constants that must decode.
func mustDecode(s string) []byte {
	b, err := Base58Decode(s)
	if err != nil {
		panic("pump: address konstan tidak valid: " + s)
	}
	return b
}

// b64 is shorthand for base64 encoding of transaction bytes.
func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

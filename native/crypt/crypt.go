// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package crypt implements the PDF Standard Security Handler (ISO 32000-2 §7.6)
// for empty user passwords across Revisions 2, 3, 4 (RC4 40-128 bit and
// AES-128-CBC /AESV2) and Revisions 5, 6 (AES-256-CBC /AESV3 including
// Algorithm 2.B).
//
// Documents requiring a non-empty user password decline cleanly with
// native.FeatureEncryptedPassword; public-key security handlers decline with
// native.FeatureCryptPubKey.
package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"

	"nimbleterminal.dev/ntpdf/native"
)

var pdfPadding = [32]byte{
	0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41,
	0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
	0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80,
	0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
}

// Method identifies the symmetric cipher applied to streams or strings.
type Method string

const (
	MethodIdentity Method = "Identity"
	MethodRC4      Method = "V2"
	MethodAES128   Method = "AESV2"
	MethodAES256   Method = "AESV3"
)

// CryptFilter describes an entry in the /Encrypt /CF dictionary (PDF 1.5+).
type CryptFilter struct {
	CFM    string // "None", "V2", "AESV2", or "AESV3"
	Length int    // Key length in bytes or bits (optional)
}

// Params holds extracted fields from the trailer /Encrypt dictionary and /ID.
type Params struct {
	EncryptObjID    int // Indirect object ID of /Encrypt (0 if direct); never decrypted
	Filter          string
	SubFilter       string
	V               int
	R               int
	LengthBits      int
	P               int32
	O               []byte
	U               []byte
	OE              []byte
	UE              []byte
	Perms           []byte
	EncryptMetadata bool
	HasEncryptMeta  bool
	StmF            string
	StrF            string
	CF              map[string]CryptFilter
	ID0             []byte
}

// Handler authenticates an encrypted PDF and decrypts indirect strings/streams.
type Handler struct {
	encryptObjID    int
	encryptMetadata bool
	fileKey         []byte // 5..16 bytes for R2..R4, 32 bytes for R5/R6
	stmMethod       Method
	strMethod       Method
	features        []native.Feature
}

// NewHandler validates p against profile and authenticates with the empty user
// password ("").
func NewHandler(p Params, profile native.Profile) (*Handler, error) {
	if p.Filter != "" && p.Filter != "Standard" {
		return nil, native.Decline(fmt.Sprintf("security handler %q", p.Filter), native.FeatureCryptPubKey)
	}
	if p.SubFilter != "" {
		return nil, native.Decline(fmt.Sprintf("security subfilter %q", p.SubFilter), native.FeatureCryptPubKey)
	}
	encMeta := true
	if p.HasEncryptMeta {
		encMeta = p.EncryptMetadata
	}

	h := &Handler{
		encryptObjID:    p.EncryptObjID,
		encryptMetadata: encMeta,
	}

	switch p.V {
	case 1, 2:
		if p.R != 2 && p.R != 3 {
			return nil, fmt.Errorf("native/crypt: unsupported V=%d R=%d combination", p.V, p.R)
		}
		keyLen := 5
		if p.V == 2 {
			bits := p.LengthBits
			if bits == 0 {
				bits = 40
			}
			if bits < 40 || bits > 128 || bits%8 != 0 {
				return nil, fmt.Errorf("native/crypt: invalid V=2 Length=%d", bits)
			}
			keyLen = bits / 8
		}
		ek, ok, err := authenticateR2R4(p, keyLen, encMeta)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, native.Decline("document requires non-empty user password", native.FeatureEncryptedPassword)
		}
		h.fileKey = ek
		h.stmMethod = MethodRC4
		h.strMethod = MethodRC4
		h.features = []native.Feature{native.FeatureEncrypted, native.FeatureCryptRC4}

	case 4:
		if p.R != 4 {
			return nil, fmt.Errorf("native/crypt: unsupported V=4 R=%d", p.R)
		}
		bits := p.LengthBits
		if bits == 0 {
			bits = 128
		}
		if bits < 40 || bits > 128 || bits%8 != 0 {
			return nil, fmt.Errorf("native/crypt: invalid V=4 Length=%d", bits)
		}
		stmMethod, err := resolveCFMethod(p.StmF, p.CF, false)
		if err != nil {
			return nil, err
		}
		strMethod, err := resolveCFMethod(p.StrF, p.CF, false)
		if err != nil {
			return nil, err
		}
		ek, ok, err := authenticateR2R4(p, bits/8, encMeta)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, native.Decline("document requires non-empty user password", native.FeatureEncryptedPassword)
		}
		h.fileKey = ek
		h.stmMethod = stmMethod
		h.strMethod = strMethod
		h.features = collectFeatures(stmMethod, strMethod)

	case 5:
		if p.R != 5 && p.R != 6 {
			return nil, fmt.Errorf("native/crypt: unsupported V=5 R=%d", p.R)
		}
		stmMethod, err := resolveCFMethod(p.StmF, p.CF, true)
		if err != nil {
			return nil, err
		}
		strMethod, err := resolveCFMethod(p.StrF, p.CF, true)
		if err != nil {
			return nil, err
		}
		fek, ok, err := authenticateR5R6(p)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, native.Decline("document requires non-empty user password", native.FeatureEncryptedPassword)
		}
		h.fileKey = fek
		h.stmMethod = stmMethod
		h.strMethod = strMethod
		h.features = collectFeatures(stmMethod, strMethod)

	default:
		return nil, fmt.Errorf("native/crypt: unsupported security V=%d R=%d", p.V, p.R)
	}

	var declined []native.Feature
	for _, f := range h.features {
		if !profile.SupportsAndAllows(f) {
			declined = append(declined, f)
		}
	}
	if len(declined) > 0 {
		return nil, native.Decline("encryption disallowed by profile or unsupported", declined...)
	}
	return h, nil
}

// Features returns the canonical encryption features detected on this document
// (even prior to password verification when InspectHandlerFeatures is used).
func (h *Handler) Features() []native.Feature {
	if h == nil {
		return nil
	}
	return h.features
}

// InspectParamsFeatures classifies the encryption features declared by p without
// failing on password mismatches, so native/inventory can report both the cipher
// family and encrypted-password when locked.
func InspectParamsFeatures(p Params) ([]native.Feature, error) {
	if p.Filter != "" && p.Filter != "Standard" {
		return []native.Feature{native.FeatureEncrypted, native.FeatureCryptPubKey}, nil
	}
	if p.SubFilter != "" {
		return []native.Feature{native.FeatureEncrypted, native.FeatureCryptPubKey}, nil
	}
	encMeta := true
	if p.HasEncryptMeta {
		encMeta = p.EncryptMetadata
	}
	feats := []native.Feature{native.FeatureEncrypted}
	switch p.V {
	case 1, 2:
		feats = append(feats, native.FeatureCryptRC4)
		keyLen := 5
		if p.V == 2 && p.LengthBits >= 40 && p.LengthBits <= 128 && p.LengthBits%8 == 0 {
			keyLen = p.LengthBits / 8
		}
		if _, ok, err := authenticateR2R4(p, keyLen, encMeta); err == nil && !ok {
			feats = append(feats, native.FeatureEncryptedPassword)
		}
	case 4:
		stmM, _ := resolveCFMethod(p.StmF, p.CF, false)
		strM, _ := resolveCFMethod(p.StrF, p.CF, false)
		feats = append(feats, collectFeatures(stmM, strM)...)
		keyLen := 16
		if p.LengthBits >= 40 && p.LengthBits <= 128 && p.LengthBits%8 == 0 {
			keyLen = p.LengthBits / 8
		}
		if _, ok, err := authenticateR2R4(p, keyLen, encMeta); err == nil && !ok {
			feats = append(feats, native.FeatureEncryptedPassword)
		}
	case 5:
		stmM, _ := resolveCFMethod(p.StmF, p.CF, true)
		strM, _ := resolveCFMethod(p.StrF, p.CF, true)
		feats = append(feats, collectFeatures(stmM, strM)...)
		if _, ok, err := authenticateR5R6(p); err == nil && !ok {
			feats = append(feats, native.FeatureEncryptedPassword)
		}
	}
	return native.NormalizeFeatures(feats), nil
}

func collectFeatures(stm, str Method) []native.Feature {
	out := []native.Feature{native.FeatureEncrypted}
	add := func(m Method) {
		switch m {
		case MethodRC4:
			out = append(out, native.FeatureCryptRC4)
		case MethodAES128:
			out = append(out, native.FeatureCryptAES128)
		case MethodAES256:
			out = append(out, native.FeatureCryptAES256)
		}
	}
	add(stm)
	add(str)
	return native.NormalizeFeatures(out)
}

func resolveCFMethod(name string, cf map[string]CryptFilter, isV5 bool) (Method, error) {
	if name == "" || name == "Identity" {
		return MethodIdentity, nil
	}
	entry, ok := cf[name]
	if !ok {
		if isV5 {
			return MethodAES256, nil
		}
		return "", fmt.Errorf("native/crypt: missing /CF entry %q", name)
	}
	switch entry.CFM {
	case "", "None", "Identity":
		return MethodIdentity, nil
	case "V2":
		return MethodRC4, nil
	case "AESV2":
		return MethodAES128, nil
	case "AESV3":
		return MethodAES256, nil
	default:
		return "", fmt.Errorf("native/crypt: unsupported /CFM %q", entry.CFM)
	}
}

func authenticateR2R4(p Params, keyLen int, encMeta bool) ([]byte, bool, error) {
	if len(p.O) < 32 || len(p.U) < 32 {
		return nil, false, errors.New("native/crypt: /O or /U shorter than 32 bytes")
	}
	md := md5.New()
	md.Write(pdfPadding[:]) // Empty password padded
	md.Write(p.O[:32])
	var pBuf [4]byte
	binary.LittleEndian.PutUint32(pBuf[:], uint32(p.P))
	md.Write(pBuf[:])
	md.Write(p.ID0)
	if p.R >= 4 && !encMeta {
		md.Write([]byte{0xff, 0xff, 0xff, 0xff})
	}
	digest := md.Sum(nil)
	if p.R >= 3 {
		for i := 0; i < 50; i++ {
			sum := md5.Sum(digest[:keyLen])
			digest = sum[:]
		}
	}
	ek := make([]byte, keyLen)
	copy(ek, digest[:keyLen])

	if p.R == 2 {
		var check [32]byte
		c, err := rc4.NewCipher(ek)
		if err != nil {
			return nil, false, err
		}
		c.XORKeyStream(check[:], pdfPadding[:])
		return ek, subtle.ConstantTimeCompare(check[:], p.U[:32]) == 1, nil
	}

	uh := md5.New()
	uh.Write(pdfPadding[:])
	uh.Write(p.ID0)
	block := uh.Sum(nil)
	c, err := rc4.NewCipher(ek)
	if err != nil {
		return nil, false, err
	}
	c.XORKeyStream(block, block)
	xk := make([]byte, len(ek))
	for step := 1; step <= 19; step++ {
		for j := range ek {
			xk[j] = ek[j] ^ byte(step)
		}
		c2, _ := rc4.NewCipher(xk)
		c2.XORKeyStream(block, block)
	}
	return ek, subtle.ConstantTimeCompare(block[:16], p.U[:16]) == 1, nil
}

func authenticateR5R6(p Params) ([]byte, bool, error) {
	if len(p.U) < 48 || len(p.UE) < 32 {
		return nil, false, errors.New("native/crypt: V=5 /U or /UE truncated")
	}
	uValSalt := p.U[32:40]
	uKeySalt := p.U[40:48]

	var valHash [32]byte
	var keyHash [32]byte
	if p.R == 5 {
		valHash = sha256.Sum256(uValSalt)
		keyHash = sha256.Sum256(uKeySalt)
	} else {
		valHash = alg2BR6(nil, uValSalt, nil)
		keyHash = alg2BR6(nil, uKeySalt, nil)
	}
	if subtle.ConstantTimeCompare(valHash[:], p.U[0:32]) != 1 {
		return nil, false, nil
	}

	blk, err := aes.NewCipher(keyHash[:])
	if err != nil {
		return nil, false, err
	}
	var zeroIV [16]byte
	fek := make([]byte, 32)
	cipher.NewCBCDecrypter(blk, zeroIV[:]).CryptBlocks(fek, p.UE[0:32])

	if p.R == 6 && len(p.Perms) >= 16 {
		pBlk, err := aes.NewCipher(fek)
		if err != nil {
			return nil, false, err
		}
		var permsPlain [16]byte
		pBlk.Decrypt(permsPlain[:], p.Perms[:16])
		if permsPlain[9] != 'a' || permsPlain[10] != 'd' || permsPlain[11] != 'b' {
			return nil, false, errors.New("native/crypt: R=6 /Perms signature mismatch")
		}
	}
	return fek, true, nil
}

// alg2BR6 implements ISO 32000-2 §7.6.4.3.4 Algorithm 2.B (Revision 6 iterative KDF).
func alg2BR6(pw, salt, userKey []byte) [32]byte {
	if len(pw) > 127 {
		pw = pw[:127]
	}
	h0 := sha256.New()
	h0.Write(pw)
	h0.Write(salt)
	h0.Write(userKey)
	K := h0.Sum(nil)

	// Bound iterations safely (spec guarantees termination quickly after round 64;
	// hard ceiling 512 guards against hypothetical CPU anomalies).
	for round := 0; round < 512; round++ {
		unitLen := len(pw) + len(K) + len(userKey)
		K1 := make([]byte, 0, unitLen*64)
		for r := 0; r < 64; r++ {
			K1 = append(K1, pw...)
			K1 = append(K1, K...)
			K1 = append(K1, userKey...)
		}
		blk, _ := aes.NewCipher(K[:16])
		E := make([]byte, len(K1))
		cipher.NewCBCEncrypter(blk, K[16:32]).CryptBlocks(E, K1)

		sumMod3 := 0
		for i := 0; i < 16; i++ {
			sumMod3 += int(E[i])
		}
		switch sumMod3 % 3 {
		case 0:
			s := sha256.Sum256(E)
			K = s[:]
		case 1:
			s := sha512.Sum384(E)
			K = s[:]
		case 2:
			s := sha512.Sum512(E)
			K = s[:]
		}
		lastByte := int(E[len(E)-1])
		if round >= 63 && lastByte <= round-31 {
			break
		}
	}
	var out [32]byte
	copy(out[:], K[:32])
	return out
}

// DecryptString decrypts a PDF string belonging to indirect object (objNum, genNum).
func (h *Handler) DecryptString(objNum, genNum int, raw []byte) ([]byte, error) {
	if h == nil || objNum <= 0 || objNum == h.encryptObjID || len(raw) == 0 {
		out := make([]byte, len(raw))
		copy(out, raw)
		return out, nil
	}
	return h.decrypt(h.strMethod, objNum, genNum, raw)
}

// DecryptStream decrypts a PDF stream belonging to indirect object (objNum, genNum).
func (h *Handler) DecryptStream(objNum, genNum int, raw []byte, isMetadata, hasIdentityCryptFilter bool) ([]byte, error) {
	if h == nil || objNum <= 0 || objNum == h.encryptObjID || hasIdentityCryptFilter || (isMetadata && !h.encryptMetadata) {
		out := make([]byte, len(raw))
		copy(out, raw)
		return out, nil
	}
	return h.decrypt(h.stmMethod, objNum, genNum, raw)
}

func (h *Handler) decrypt(method Method, objNum, genNum int, src []byte) ([]byte, error) {
	switch method {
	case MethodIdentity:
		out := make([]byte, len(src))
		copy(out, src)
		return out, nil

	case MethodRC4:
		key := h.deriveObjectKey(objNum, genNum, false)
		c, err := rc4.NewCipher(key)
		if err != nil {
			return nil, err
		}
		out := make([]byte, len(src))
		c.XORKeyStream(out, src)
		return out, nil

	case MethodAES128:
		key := h.deriveObjectKey(objNum, genNum, true)
		return decryptAESCBC(key, src)

	case MethodAES256:
		return decryptAESCBC(h.fileKey, src)

	default:
		return nil, fmt.Errorf("native/crypt: unknown cipher method %q", method)
	}
}

func (h *Handler) deriveObjectKey(objNum, genNum int, isAES bool) []byte {
	md := md5.New()
	md.Write(h.fileKey)
	md.Write([]byte{byte(objNum), byte(objNum >> 8), byte(objNum >> 16)})
	md.Write([]byte{byte(genNum), byte(genNum >> 8)})
	if isAES {
		md.Write([]byte{'s', 'A', 'l', 'T'})
	}
	sum := md.Sum(nil)
	n := min(len(h.fileKey)+5, 16)
	return sum[:n]
}

func decryptAESCBC(key, src []byte) ([]byte, error) {
	if len(src) == 0 {
		return []byte{}, nil
	}
	if len(src) < 16 {
		return nil, errors.New("native/crypt: AES ciphertext shorter than 16-byte IV")
	}
	iv := src[:16]
	body := src[16:]
	if len(body) == 0 {
		return []byte{}, nil
	}
	if len(body)%16 != 0 {
		return nil, errors.New("native/crypt: AES ciphertext body not a multiple of 16 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(body))
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(plain, body)

	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > 16 || pad > len(plain) {
		return nil, errors.New("native/crypt: invalid PKCS#7 padding length")
	}
	for i := len(plain) - pad; i < len(plain); i++ {
		if int(plain[i]) != pad {
			return nil, errors.New("native/crypt: corrupt PKCS#7 padding bytes")
		}
	}
	return plain[:len(plain)-pad], nil
}

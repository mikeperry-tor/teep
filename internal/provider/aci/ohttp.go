package aci

import (
	"crypto/mlkem"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"

	"golang.org/x/crypto/curve25519"
)

const ohttpAlgo = "ohttp-mlkem768-x25519-hkdf-sha256-aes-256-gcm"

// ACI OHTTP §2.1 permits a current and a next configuration. Their
// one-byte wire identifiers and their keyset IDs are separate namespaces.
func checkOHTTPKeys(keys []aciKey) error {
	var ids [2]byte
	count := 0
	for i, k := range keys {
		if k.Algo != ohttpAlgo {
			continue
		}
		if count == len(ids) {
			return errors.New("more than two OHTTP keys")
		}
		if k.KeyID == "" || strings.TrimSpace(k.KeyID) != k.KeyID {
			return errors.New("invalid OHTTP key ID")
		}
		for j, other := range keys {
			if i != j && k.KeyID == other.KeyID {
				return errors.New("conflicting OHTTP key ID")
			}
		}
		id, err := ohttpConfigID(k.PublicKey)
		if err != nil {
			return err
		}
		if count > 0 && subtle.ConstantTimeByteEq(ids[0], id) == 1 {
			return errors.New("duplicate OHTTP configuration identifier")
		}
		ids[count] = id
		count++
	}
	return nil
}

// ohttpConfigID validates one RFC 9458 §3.1 configuration. It does not
// authorize an OHTTP exchange or change the bytes used for the digest.
func ohttpConfigID(encoded string) (byte, error) {
	const (
		start  = 3 // identifier and KEM
		x25519 = start + mlkem.EncapsulationKeySize768
		end    = x25519 + curve25519.PointSize
		size   = end + 6 // vector length, KDF and AEAD
	)
	if len(encoded) != hex.EncodedLen(size) || strings.ContainsAny(encoded, "ABCDEF") {
		return 0, errors.New("invalid OHTTP configuration encoding")
	}
	b, err := hex.DecodeString(encoded)
	if err != nil || b[1] != 0x64 || b[2] != 0x7a || string(b[end:]) != "\x00\x04\x00\x01\x00\x02" {
		return 0, errors.New("invalid OHTTP configuration")
	}
	sum := sha256.Sum256(b[start:end])
	if subtle.ConstantTimeByteEq(sum[0], b[0]) != 1 {
		return 0, errors.New("OHTTP key identifier mismatch")
	}
	if _, err := mlkem.NewEncapsulationKey768(b[start:x25519]); err != nil {
		return 0, errors.New("invalid OHTTP ML-KEM key")
	}
	if _, err := curve25519.X25519(curve25519.Basepoint, b[x25519:end]); err != nil {
		return 0, errors.New("invalid OHTTP X25519 key")
	}
	return b[0], nil
}

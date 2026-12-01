package verify

import (
	"crypto"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// sigV3 is an RFC 4880 §5.2.2 version 3 signature (still used by
// openSUSE's rpm signing). go-crypto only parses v4+.
type sigV3 struct {
	sigType   byte
	created   [4]byte
	keyID     uint64
	pubAlgo   byte
	hash      crypto.Hash
	hashLeft  [2]byte
	rsaSValue []byte
}

// parsePacketBody strips an OpenPGP packet header (old or new format) and
// returns tag and body.
func parsePacketBody(b []byte) (tag byte, body []byte, err error) {
	if len(b) < 2 || b[0]&0x80 == 0 {
		return 0, nil, errors.New("not an OpenPGP packet")
	}
	if b[0]&0x40 != 0 { // new format
		tag = b[0] & 0x3f
		l := int(b[1])
		switch {
		case l < 192:
			body, err = sub(b, 2, l)
			return tag, body, err
		case l < 224:
			if len(b) < 3 {
				return 0, nil, io.ErrUnexpectedEOF
			}
			body, err = sub(b, 3, (l-192)<<8+int(b[2])+192)
			return tag, body, err
		case l == 255:
			if len(b) < 6 {
				return 0, nil, io.ErrUnexpectedEOF
			}
			body, err = sub(b, 6, int(binary.BigEndian.Uint32(b[2:6])))
			return tag, body, err
		}
		return 0, nil, errors.New("partial packet lengths unsupported")
	}
	tag = (b[0] >> 2) & 0x0f
	switch b[0] & 3 {
	case 0:
		body, err = sub(b, 2, int(b[1]))
		return tag, body, err
	case 1:
		if len(b) < 3 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		body, err = sub(b, 3, int(binary.BigEndian.Uint16(b[1:3])))
		return tag, body, err
	case 2:
		if len(b) < 5 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		body, err = sub(b, 5, int(binary.BigEndian.Uint32(b[1:5])))
		return tag, body, err
	}
	return tag, b[1:], nil // indeterminate length: rest of input
}

func sub(b []byte, start, n int) ([]byte, error) {
	if start+n > len(b) || n < 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return b[start : start+n], nil
}

var v3Hashes = map[byte]crypto.Hash{2: crypto.SHA1, 8: crypto.SHA256, 9: crypto.SHA384, 10: crypto.SHA512, 11: crypto.SHA224}

// parseV3 returns a v3 signature, or nil if sig is not one.
func parseV3(sig []byte) (*sigV3, error) {
	tag, body, err := parsePacketBody(sig)
	if err != nil || tag != 2 || len(body) < 19 || body[0] != 3 {
		return nil, nil
	}
	if body[1] != 5 {
		return nil, errors.New("v3 signature: bad hashed length")
	}
	s := &sigV3{sigType: body[2], keyID: binary.BigEndian.Uint64(body[7:15]), pubAlgo: body[15]}
	copy(s.created[:], body[3:7])
	h, ok := v3Hashes[body[16]]
	if !ok {
		return nil, fmt.Errorf("v3 signature: unsupported hash %d", body[16])
	}
	s.hash = h
	copy(s.hashLeft[:], body[17:19])
	if s.pubAlgo != 1 && s.pubAlgo != 3 { // RSA (sign or encrypt+sign)
		return nil, fmt.Errorf("v3 signature: unsupported public key algorithm %d", s.pubAlgo)
	}
	mpi := body[19:]
	if len(mpi) < 2 {
		return nil, io.ErrUnexpectedEOF
	}
	bits := int(binary.BigEndian.Uint16(mpi))
	n := (bits + 7) / 8
	if len(mpi) < 2+n {
		return nil, io.ErrUnexpectedEOF
	}
	s.rsaSValue = mpi[2 : 2+n]
	return s, nil
}

// verifyV3 checks a v3 RSA signature over signed with a key from ring.
func verifyV3(ring openpgp.EntityList, s *sigV3, signed io.Reader) error {
	if !s.hash.Available() {
		return errors.New("v3 signature: hash unavailable")
	}
	h := s.hash.New()
	if _, err := io.Copy(h, signed); err != nil {
		return err
	}
	h.Write([]byte{s.sigType})
	h.Write(s.created[:])
	digest := h.Sum(nil)
	if digest[0] != s.hashLeft[0] || digest[1] != s.hashLeft[1] {
		return errors.New("OpenPGP signature check failed: v3 hash prefix mismatch")
	}
	keys := ring.KeysById(s.keyID)
	if len(keys) == 0 {
		return fmt.Errorf("OpenPGP signature check failed: unknown signer %016X", s.keyID)
	}
	for _, k := range keys {
		pub, ok := k.PublicKey.PublicKey.(*rsa.PublicKey)
		if !ok {
			continue
		}
		// left-pad the signature to the modulus size
		sv := new(big.Int).SetBytes(s.rsaSValue).FillBytes(make([]byte, pub.Size()))
		if rsa.VerifyPKCS1v15(pub, s.hash, digest, sv) == nil {
			return nil
		}
	}
	return errors.New("OpenPGP signature check failed: v3 RSA verification failure")
}

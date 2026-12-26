// SPDX-License-Identifier: AGPL-3.0-or-later

package tpm

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

type mockTransport struct {
	ak      *ecdsa.PrivateKey
	pcrs    map[int][]byte
	cleared bool
}

func (m *mockTransport) Close() error { return nil }

func (m *mockTransport) Transmit(cmd []byte) ([]byte, error) {
	code := binary.BigEndian.Uint32(cmd[6:10])
	switch code {
	case cmdFlushContext:
		return mockResp(nil), nil
	case cmdClear:
		m.cleared = true
		return mockResp(nil), nil
	case cmdCreatePrimary:
		var body bytes.Buffer
		_ = binary.Write(&body, binary.BigEndian, uint32(0x80000001))
		var pubArea bytes.Buffer
		_ = binary.Write(&pubArea, binary.BigEndian, algECC)
		_ = binary.Write(&pubArea, binary.BigEndian, algSHA256)
		_ = binary.Write(&pubArea, binary.BigEndian, attrSignEncrypt)
		writeSized2B(&pubArea, nil)
		_ = binary.Write(&pubArea, binary.BigEndian, algNull)
		_ = binary.Write(&pubArea, binary.BigEndian, algECDSA)
		_ = binary.Write(&pubArea, binary.BigEndian, algSHA256)
		_ = binary.Write(&pubArea, binary.BigEndian, eccNISTP256)
		_ = binary.Write(&pubArea, binary.BigEndian, algNull)
		xb := make([]byte, 32)
		yb := make([]byte, 32)
		m.ak.X.FillBytes(xb)
		m.ak.Y.FillBytes(yb)
		writeSized2B(&pubArea, xb)
		writeSized2B(&pubArea, yb)
		var params bytes.Buffer
		writeSized2B(&params, pubArea.Bytes())
		_ = binary.Write(&body, binary.BigEndian, uint32(params.Len()))
		_, _ = body.Write(params.Bytes())
		return mockResp(body.Bytes()), nil
	case cmdQuote:
		r := bytes.NewReader(cmd[10:])
		var handle uint32
		_ = binary.Read(r, binary.BigEndian, &handle)
		var authSz uint32
		_ = binary.Read(r, binary.BigEndian, &authSz)
		authSkip := make([]byte, int(authSz))
		_, _ = r.Read(authSkip)
		nonce, _ := readSized2B(r)
		var att bytes.Buffer
		_ = binary.Write(&att, binary.BigEndian, AttestMagic)
		_ = binary.Write(&att, binary.BigEndian, AttestQuote)
		writeSized2B(&att, []byte("akname"))
		writeSized2B(&att, nonce)
		_ = binary.Write(&att, binary.BigEndian, uint64(1))
		_ = binary.Write(&att, binary.BigEndian, uint32(0))
		_ = binary.Write(&att, binary.BigEndian, uint32(1))
		att.WriteByte(0)
		_ = binary.Write(&att, binary.BigEndian, uint64(0x2025010100000001))
		_ = binary.Write(&att, binary.BigEndian, uint32(1))
		_ = binary.Write(&att, binary.BigEndian, algSHA256)
		att.WriteByte(3)
		_, _ = att.Write([]byte{0x01, 0x00, 0x00})
		pcr0 := m.pcrs[0]
		pd := sha256.Sum256(pcr0)
		writeSized2B(&att, pd[:])
		attDigest := sha256.Sum256(att.Bytes())
		sigR, sigS, err := ecdsa.Sign(rand.Reader, m.ak, attDigest[:])
		if err != nil {
			return nil, err
		}
		var params bytes.Buffer
		writeSized2B(&params, att.Bytes())
		_ = binary.Write(&params, binary.BigEndian, algECDSA)
		_ = binary.Write(&params, binary.BigEndian, algSHA256)
		writeSized2B(&params, sigR.Bytes())
		writeSized2B(&params, sigS.Bytes())
		var body bytes.Buffer
		_ = binary.Write(&body, binary.BigEndian, uint32(params.Len()))
		_, _ = body.Write(params.Bytes())
		return mockResp(body.Bytes()), nil
	case cmdPCRRead:
		var body bytes.Buffer
		_ = binary.Write(&body, binary.BigEndian, uint32(1))
		_ = binary.Write(&body, binary.BigEndian, uint32(1))
		_ = binary.Write(&body, binary.BigEndian, algSHA256)
		body.WriteByte(3)
		_, _ = body.Write([]byte{0x01, 0x00, 0x00})
		_ = binary.Write(&body, binary.BigEndian, uint32(1))
		writeSized2B(&body, m.pcrs[0])
		return mockResp(body.Bytes()), nil
	default:
		var resp bytes.Buffer
		_ = binary.Write(&resp, binary.BigEndian, tagNoSessions)
		_ = binary.Write(&resp, binary.BigEndian, uint32(10))
		_ = binary.Write(&resp, binary.BigEndian, uint32(0x143))
		return resp.Bytes(), nil
	}
}

func mockResp(params []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, tagNoSessions)
	_ = binary.Write(&b, binary.BigEndian, uint32(10+len(params)))
	_ = binary.Write(&b, binary.BigEndian, uint32(0))
	_, _ = b.Write(params)
	return b.Bytes()
}

func TestMockTPMCollectEvidenceAndClear(t *testing.T) {
	ak, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pcr0 := sha256.Sum256([]byte("boot-measure"))
	mt := &mockTransport{
		ak:   ak,
		pcrs: map[int][]byte{0: pcr0[:]},
	}
	c := NewClient(mt)
	ev, err := c.CollectEvidence(AttestRequest{
		NonceHex: hex.EncodeToString(bytes.Repeat([]byte{0xAB}, 32)),
		PCRBank:  "sha256",
		PCRs:     []int{0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ev.SigAlg != "ecdsa" || ev.PCRs[0] != hex.EncodeToString(pcr0[:]) {
		t.Fatalf("unexpected evidence: %+v", ev)
	}
	if err := c.Clear(); err != nil {
		t.Fatal(err)
	}
	if !mt.cleared {
		t.Fatal("expected TPM clear to execute")
	}
}

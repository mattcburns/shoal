// SPDX-License-Identifier: AGPL-3.0-or-later

package tpm

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
)

const (
	tagNoSessions uint16 = 0x8001
	tagSessions   uint16 = 0x8002

	cmdCreatePrimary uint32 = 0x00000131
	cmdNVRead        uint32 = 0x0000014E
	cmdQuote         uint32 = 0x00000158
	cmdFlushContext  uint32 = 0x00000165
	cmdNVReadPublic  uint32 = 0x00000169
	cmdReadPublic    uint32 = 0x00000173
	cmdPCRRead       uint32 = 0x0000017E
	cmdClear         uint32 = 0x00000126

	rhOwner       uint32 = 0x40000001
	rhEndorsement uint32 = 0x4000000B
	rhLockout     uint32 = 0x4000000A
	rsPW          uint32 = 0x40000009

	algRSA    uint16 = 0x0001
	algSHA256 uint16 = 0x000B
	algSHA384 uint16 = 0x000C
	algNull   uint16 = 0x0010
	algRSASSA uint16 = 0x0014
	algECDSA  uint16 = 0x0018
	algECC    uint16 = 0x0023

	eccNISTP256 uint16 = 0x0003
	eccNISTP384 uint16 = 0x0004

	attrFixedTPM         uint32 = 0x00000002
	attrFixedParent      uint32 = 0x00000010
	attrSensitiveDataOri uint32 = 0x00000020
	attrUserWithAuth     uint32 = 0x00000040
	attrRestricted       uint32 = 0x00010000
	attrSignEncrypt      uint32 = 0x00040000

	NVIndexEKCertRSA uint32 = 0x01C00002
	NVIndexEKCertECC uint32 = 0x01C0000A

	AttestMagic uint32 = 0xFF544347
	AttestQuote uint16 = 0x8018
)

var ErrUnsupportedPlatform = errors.New("tpm: unsupported platform (requires linux /dev/tpmrm0)")

type Transport interface {
	Transmit(cmd []byte) ([]byte, error)
	Close() error
}

type AttestRequest struct {
	NonceHex string `json:"nonce_hex"`
	PCRBank  string `json:"pcr_bank,omitempty"`
	PCRs     []int  `json:"pcrs,omitempty"`
	AKAlg    string `json:"ak_alg,omitempty"`
}

type AttestEvidence struct {
	NonceHex          string         `json:"nonce_hex"`
	AttestBytesBase64 string         `json:"attest_bytes_base64"`
	SignatureBase64   string         `json:"signature_base64"`
	SigAlg            string         `json:"sig_alg"`
	HashAlg           string         `json:"hash_alg"`
	AKPublicDERBase64 string         `json:"ak_public_der_base64"`
	EKPublicDERBase64 string         `json:"ek_public_der_base64,omitempty"`
	EKCertDERBase64   string         `json:"ek_cert_der_base64,omitempty"`
	EKChainDERBase64  []string       `json:"ek_chain_der_base64,omitempty"`
	PCRBank           string         `json:"pcr_bank"`
	PCRs              map[int]string `json:"pcrs"`
	EventLogBase64    string         `json:"event_log_base64,omitempty"`
	FirmwareVersion   string         `json:"firmware_version,omitempty"`
	SecureBootState   string         `json:"secure_boot_state,omitempty"`
}

type Client struct {
	tr Transport
}

func NewClient(tr Transport) *Client {
	return &Client{tr: tr}
}

func (c *Client) Close() error {
	if c == nil || c.tr == nil {
		return nil
	}
	return c.tr.Close()
}

func (c *Client) transmit(cmd []byte) ([]byte, error) {
	if c == nil || c.tr == nil {
		return nil, errors.New("tpm: transport is nil")
	}
	resp, err := c.tr.Transmit(cmd)
	if err != nil {
		return nil, err
	}
	if len(resp) < 10 {
		return nil, fmt.Errorf("tpm: truncated response (%d bytes)", len(resp))
	}
	rc := binary.BigEndian.Uint32(resp[6:10])
	if rc != 0 {
		return nil, fmt.Errorf("tpm: command returned error 0x%08x", rc)
	}
	return resp[10:], nil
}

func buildCommand(tag uint16, code uint32, body []byte) []byte {
	var buf bytes.Buffer
	total := uint32(10)
	bLen := len(body)
	if bLen >= 0 && uint64(bLen) <= math.MaxUint32-10 {
		total += uint32(bLen)
	}
	_ = binary.Write(&buf, binary.BigEndian, tag)
	_ = binary.Write(&buf, binary.BigEndian, total)
	_ = binary.Write(&buf, binary.BigEndian, code)
	_, _ = buf.Write(body)
	return buf.Bytes()
}

func appendPWAuth(b *bytes.Buffer) {
	var sess bytes.Buffer
	_ = binary.Write(&sess, binary.BigEndian, rsPW)
	_ = binary.Write(&sess, binary.BigEndian, uint16(0))
	sess.WriteByte(0)
	_ = binary.Write(&sess, binary.BigEndian, uint16(0))
	sLen := sess.Len()
	if sLen >= 0 && uint64(sLen) <= math.MaxUint32 {
		_ = binary.Write(b, binary.BigEndian, uint32(sLen))
	}
	_, _ = b.Write(sess.Bytes())
}

func writeSized2B(b *bytes.Buffer, data []byte) {
	dLen := min(len(data), math.MaxUint16)
	_ = binary.Write(b, binary.BigEndian, uint16(dLen))
	_, _ = b.Write(data[:dLen])
}

func readSized2B(r *bytes.Reader) ([]byte, error) {
	var n uint16
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	out := make([]byte, int(n))
	if n == 0 {
		return out, nil
	}
	if _, err := r.Read(out); err != nil {
		return nil, err
	}
	return out, nil
}

func encodePCRSelection(hashAlg uint16, pcrs []int) []byte {
	var mask [3]byte
	for _, p := range pcrs {
		if p >= 0 && p < 24 {
			mask[p/8] |= 1 << uint(p%8)
		}
	}
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(1))
	_ = binary.Write(&b, binary.BigEndian, hashAlg)
	b.WriteByte(3)
	_, _ = b.Write(mask[:])
	return b.Bytes()
}

func hashAlgFromBank(bank string) (alg uint16, name string) {
	switch strings.ToLower(strings.TrimSpace(bank)) {
	case "sha384", "sha-384":
		return algSHA384, "sha384"
	default:
		return algSHA256, "sha256"
	}
}

func (c *Client) ReadPublic(handle uint32) (pubDER []byte, err error) {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, handle)
	params, err := c.transmit(buildCommand(tagNoSessions, cmdReadPublic, body.Bytes()))
	if err != nil {
		return nil, err
	}
	r := bytes.NewReader(params)
	pubArea, err := readSized2B(r)
	if err != nil {
		return nil, err
	}
	return tpmtPublicToSPKIDER(pubArea)
}

func (c *Client) FlushContext(handle uint32) error {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, handle)
	_, err := c.transmit(buildCommand(tagNoSessions, cmdFlushContext, body.Bytes()))
	return err
}

func (c *Client) Clear() error {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, rhLockout)
	appendPWAuth(&body)
	_, err := c.transmit(buildCommand(tagSessions, cmdClear, body.Bytes()))
	return err
}

func (c *Client) NVReadAll(index uint32) ([]byte, error) {
	var pubBody bytes.Buffer
	_ = binary.Write(&pubBody, binary.BigEndian, index)
	pubResp, err := c.transmit(buildCommand(tagNoSessions, cmdNVReadPublic, pubBody.Bytes()))
	if err != nil {
		return nil, err
	}
	r := bytes.NewReader(pubResp)
	nvPub, err := readSized2B(r)
	if err != nil {
		return nil, err
	}
	if len(nvPub) < 14 {
		return nil, errors.New("tpm: invalid nvPublic area")
	}
	pr := bytes.NewReader(nvPub)
	var nvIdx uint32
	var nameAlg uint16
	var attrs uint32
	_ = binary.Read(pr, binary.BigEndian, &nvIdx)
	_ = binary.Read(pr, binary.BigEndian, &nameAlg)
	_ = binary.Read(pr, binary.BigEndian, &attrs)
	if _, err := readSized2B(pr); err != nil {
		return nil, err
	}
	var dataSize uint16
	if err := binary.Read(pr, binary.BigEndian, &dataSize); err != nil {
		return nil, err
	}
	if dataSize == 0 {
		return nil, nil
	}
	out := make([]byte, 0, int(dataSize))
	const chunkMax uint16 = 512
	for offset := uint16(0); offset < dataSize; {
		sz := min(chunkMax, dataSize-offset)
		var body bytes.Buffer
		_ = binary.Write(&body, binary.BigEndian, rhOwner)
		_ = binary.Write(&body, binary.BigEndian, index)
		appendPWAuth(&body)
		_ = binary.Write(&body, binary.BigEndian, sz)
		_ = binary.Write(&body, binary.BigEndian, offset)
		resp, err := c.transmit(buildCommand(tagSessions, cmdNVRead, body.Bytes()))
		if err != nil {
			var bodySelf bytes.Buffer
			_ = binary.Write(&bodySelf, binary.BigEndian, index)
			_ = binary.Write(&bodySelf, binary.BigEndian, index)
			appendPWAuth(&bodySelf)
			_ = binary.Write(&bodySelf, binary.BigEndian, sz)
			_ = binary.Write(&bodySelf, binary.BigEndian, offset)
			resp, err = c.transmit(buildCommand(tagSessions, cmdNVRead, bodySelf.Bytes()))
			if err != nil {
				return nil, err
			}
		}
		rr := bytes.NewReader(resp)
		var paramSize uint32
		if err := binary.Read(rr, binary.BigEndian, &paramSize); err != nil {
			return nil, err
		}
		chunk, err := readSized2B(rr)
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			break
		}
		out = append(out, chunk...)
		rem := int(dataSize - offset)
		if len(chunk) >= rem {
			break
		}
		offset += uint16(min(len(chunk), rem))
	}
	return out, nil
}

func (c *Client) CreatePrimaryAK(hierarchy uint32, hashAlg uint16, useRSA bool) (handle uint32, pubDER []byte, sigAlg string, err error) {
	var sens bytes.Buffer
	writeSized2B(&sens, nil)
	writeSized2B(&sens, nil)

	var pub bytes.Buffer
	attrs := attrFixedTPM | attrFixedParent | attrSensitiveDataOri | attrUserWithAuth | attrRestricted | attrSignEncrypt
	if useRSA {
		_ = binary.Write(&pub, binary.BigEndian, algRSA)
		_ = binary.Write(&pub, binary.BigEndian, hashAlg)
		_ = binary.Write(&pub, binary.BigEndian, attrs)
		writeSized2B(&pub, nil)
		_ = binary.Write(&pub, binary.BigEndian, algNull)
		_ = binary.Write(&pub, binary.BigEndian, algRSASSA)
		_ = binary.Write(&pub, binary.BigEndian, hashAlg)
		_ = binary.Write(&pub, binary.BigEndian, uint16(2048))
		_ = binary.Write(&pub, binary.BigEndian, uint32(0))
		writeSized2B(&pub, nil)
		sigAlg = "rsassa"
	} else {
		curve := eccNISTP256
		if hashAlg == algSHA384 {
			curve = eccNISTP384
		}
		_ = binary.Write(&pub, binary.BigEndian, algECC)
		_ = binary.Write(&pub, binary.BigEndian, hashAlg)
		_ = binary.Write(&pub, binary.BigEndian, attrs)
		writeSized2B(&pub, nil)
		_ = binary.Write(&pub, binary.BigEndian, algNull)
		_ = binary.Write(&pub, binary.BigEndian, algECDSA)
		_ = binary.Write(&pub, binary.BigEndian, hashAlg)
		_ = binary.Write(&pub, binary.BigEndian, curve)
		_ = binary.Write(&pub, binary.BigEndian, algNull)
		writeSized2B(&pub, nil)
		writeSized2B(&pub, nil)
		sigAlg = "ecdsa"
	}

	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, hierarchy)
	appendPWAuth(&body)
	writeSized2B(&body, sens.Bytes())
	writeSized2B(&body, pub.Bytes())
	writeSized2B(&body, nil)
	_ = binary.Write(&body, binary.BigEndian, uint32(0))

	resp, err := c.transmit(buildCommand(tagSessions, cmdCreatePrimary, body.Bytes()))
	if err != nil {
		return 0, nil, "", err
	}
	r := bytes.NewReader(resp)
	if err := binary.Read(r, binary.BigEndian, &handle); err != nil {
		return 0, nil, "", err
	}
	var paramSize uint32
	if err := binary.Read(r, binary.BigEndian, &paramSize); err != nil {
		_ = c.FlushContext(handle)
		return 0, nil, "", err
	}
	outPub, err := readSized2B(r)
	if err != nil {
		_ = c.FlushContext(handle)
		return 0, nil, "", err
	}
	pubDER, err = tpmtPublicToSPKIDER(outPub)
	if err != nil {
		_ = c.FlushContext(handle)
		return 0, nil, "", err
	}
	return handle, pubDER, sigAlg, nil
}

func (c *Client) Quote(akHandle uint32, nonce []byte, hashAlg uint16, pcrs []int) (attestBytes, sigBytes []byte, err error) {
	var body bytes.Buffer
	_ = binary.Write(&body, binary.BigEndian, akHandle)
	appendPWAuth(&body)
	writeSized2B(&body, nonce)
	_ = binary.Write(&body, binary.BigEndian, algNull)
	_, _ = body.Write(encodePCRSelection(hashAlg, pcrs))

	resp, err := c.transmit(buildCommand(tagSessions, cmdQuote, body.Bytes()))
	if err != nil {
		return nil, nil, err
	}
	r := bytes.NewReader(resp)
	var paramSize uint32
	if err := binary.Read(r, binary.BigEndian, &paramSize); err != nil {
		return nil, nil, err
	}
	attestBytes, err = readSized2B(r)
	if err != nil {
		return nil, nil, err
	}
	sigBytes, err = parseTPMTSignature(r)
	if err != nil {
		return nil, nil, err
	}
	return attestBytes, sigBytes, nil
}

func (c *Client) PCRRead(hashAlg uint16, pcrs []int) (map[int]string, error) {
	sorted := append([]int(nil), pcrs...)
	sort.Ints(sorted)
	out := make(map[int]string, len(sorted))
	for i := 0; i < len(sorted); i += 8 {
		end := min(i+8, len(sorted))
		chunk := sorted[i:end]
		resp, err := c.transmit(buildCommand(tagNoSessions, cmdPCRRead, encodePCRSelection(hashAlg, chunk)))
		if err != nil {
			return nil, err
		}
		r := bytes.NewReader(resp)
		var updateCounter uint32
		if err := binary.Read(r, binary.BigEndian, &updateCounter); err != nil {
			return nil, err
		}
		var selCount uint32
		if err := binary.Read(r, binary.BigEndian, &selCount); err != nil {
			return nil, err
		}
		var selected []int
		for range selCount {
			var alg uint16
			var sz byte
			if err := binary.Read(r, binary.BigEndian, &alg); err != nil {
				return nil, err
			}
			if err := binary.Read(r, binary.BigEndian, &sz); err != nil {
				return nil, err
			}
			mask := make([]byte, int(sz))
			if _, err := r.Read(mask); err != nil {
				return nil, err
			}
			for bi, mb := range mask {
				for bit := range 8 {
					if mb&(1<<uint(bit)) != 0 {
						selected = append(selected, bi*8+bit)
					}
				}
			}
		}
		var digestCount uint32
		if err := binary.Read(r, binary.BigEndian, &digestCount); err != nil {
			return nil, err
		}
		for di := range digestCount {
			d, err := readSized2B(r)
			if err != nil {
				return nil, err
			}
			if int(di) < len(selected) {
				out[selected[di]] = hex.EncodeToString(d)
			}
		}
	}
	return out, nil
}

func (c *Client) CollectEvidence(req AttestRequest) (AttestEvidence, error) {
	nonceHex := strings.TrimSpace(req.NonceHex)
	var nonce []byte
	var err error
	if nonceHex == "" {
		nonce = make([]byte, 32)
		if _, err := rand.Read(nonce); err != nil {
			return AttestEvidence{}, err
		}
		nonceHex = hex.EncodeToString(nonce)
	} else {
		nonce, err = hex.DecodeString(nonceHex)
		if err != nil || len(nonce) == 0 {
			return AttestEvidence{}, errors.New("tpm: invalid nonce_hex")
		}
	}
	hashAlg, bankName := hashAlgFromBank(req.PCRBank)
	pcrs := req.PCRs
	if len(pcrs) == 0 {
		pcrs = []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	}
	useRSA := strings.EqualFold(strings.TrimSpace(req.AKAlg), "rsa")
	akHandle, akPubDER, sigAlg, err := c.CreatePrimaryAK(rhOwner, hashAlg, useRSA)
	if err != nil && !useRSA {
		akHandle, akPubDER, sigAlg, err = c.CreatePrimaryAK(rhOwner, hashAlg, true)
	}
	if err != nil {
		return AttestEvidence{}, fmt.Errorf("tpm: create AK: %w", err)
	}
	defer func() { _ = c.FlushContext(akHandle) }()

	attestBytes, sigBytes, err := c.Quote(akHandle, nonce, hashAlg, pcrs)
	if err != nil {
		return AttestEvidence{}, fmt.Errorf("tpm: quote: %w", err)
	}
	pcrMap, err := c.PCRRead(hashAlg, pcrs)
	if err != nil {
		return AttestEvidence{}, fmt.Errorf("tpm: pcr read: %w", err)
	}
	ev := AttestEvidence{
		NonceHex:          nonceHex,
		AttestBytesBase64: base64.StdEncoding.EncodeToString(attestBytes),
		SignatureBase64:   base64.StdEncoding.EncodeToString(sigBytes),
		SigAlg:            sigAlg,
		HashAlg:           bankName,
		AKPublicDERBase64: base64.StdEncoding.EncodeToString(akPubDER),
		PCRBank:           bankName,
		PCRs:              pcrMap,
	}
	if ekPubDER, eErr := c.ReadPublic(0x81010001); eErr == nil && len(ekPubDER) > 0 {
		ev.EKPublicDERBase64 = base64.StdEncoding.EncodeToString(ekPubDER)
	}
	for _, nvIdx := range []uint32{NVIndexEKCertRSA, NVIndexEKCertECC} {
		if certDER, nErr := c.NVReadAll(nvIdx); nErr == nil && len(certDER) > 0 {
			trimmed := bytes.TrimRight(certDER, "\x00")
			if _, pErr := x509.ParseCertificate(trimmed); pErr == nil {
				ev.EKCertDERBase64 = base64.StdEncoding.EncodeToString(trimmed)
				break
			}
			ev.EKCertDERBase64 = base64.StdEncoding.EncodeToString(certDER)
			break
		}
	}
	if logBytes, lErr := readEventLog(); lErr == nil && len(logBytes) > 0 {
		ev.EventLogBase64 = base64.StdEncoding.EncodeToString(logBytes)
	}
	ev.SecureBootState = readSecureBootSummary()
	return ev, nil
}

func parseTPMTSignature(r *bytes.Reader) ([]byte, error) {
	var sigAlg uint16
	if err := binary.Read(r, binary.BigEndian, &sigAlg); err != nil {
		return nil, err
	}
	switch sigAlg {
	case algRSASSA:
		var hash uint16
		if err := binary.Read(r, binary.BigEndian, &hash); err != nil {
			return nil, err
		}
		return readSized2B(r)
	case algECDSA:
		var hash uint16
		if err := binary.Read(r, binary.BigEndian, &hash); err != nil {
			return nil, err
		}
		rBytes, err := readSized2B(r)
		if err != nil {
			return nil, err
		}
		sBytes, err := readSized2B(r)
		if err != nil {
			return nil, err
		}
		return encodeASN1ECDSASig(new(big.Int).SetBytes(rBytes), new(big.Int).SetBytes(sBytes)), nil
	default:
		return nil, fmt.Errorf("tpm: unsupported signature alg 0x%04x", sigAlg)
	}
}

func encodeASN1ECDSASig(r, s *big.Int) []byte {
	rb := derInteger(r)
	sb := derInteger(s)
	var body []byte
	body = append(body, rb...)
	body = append(body, sb...)
	out := []byte{0x30}
	out = append(out, derLength(len(body))...)
	return append(out, body...)
}

func derInteger(v *big.Int) []byte {
	b := v.Bytes()
	if len(b) == 0 {
		b = []byte{0}
	} else if b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}
	out := []byte{0x02}
	out = append(out, derLength(len(b))...)
	return append(out, b...)
}

func derLength(n int) []byte {
	if n >= 0 && n < 0x80 {
		return []byte{byte(n)}
	}
	if n >= 0 && n <= 0xff {
		return []byte{0x81, byte(n)}
	}
	hi := byte((n >> 8) & 0xff)
	lo := byte(n & 0xff)
	return []byte{0x82, hi, lo}
}

func tpmtPublicToSPKIDER(pubArea []byte) ([]byte, error) {
	r := bytes.NewReader(pubArea)
	var typ, nameAlg uint16
	var attrs uint32
	if err := binary.Read(r, binary.BigEndian, &typ); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &nameAlg); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &attrs); err != nil {
		return nil, err
	}
	if _, err := readSized2B(r); err != nil {
		return nil, err
	}
	switch typ {
	case algRSA:
		var symAlg uint16
		if err := binary.Read(r, binary.BigEndian, &symAlg); err != nil {
			return nil, err
		}
		if symAlg != algNull {
			var skip [4]byte
			_, _ = r.Read(skip[:])
		}
		var scheme uint16
		if err := binary.Read(r, binary.BigEndian, &scheme); err != nil {
			return nil, err
		}
		if scheme != algNull {
			var schemeHash uint16
			_ = binary.Read(r, binary.BigEndian, &schemeHash)
		}
		var keyBits uint16
		var exp uint32
		if err := binary.Read(r, binary.BigEndian, &keyBits); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.BigEndian, &exp); err != nil {
			return nil, err
		}
		if exp == 0 {
			exp = 65537
		}
		modBytes, err := readSized2B(r)
		if err != nil {
			return nil, err
		}
		pub := &rsa.PublicKey{
			N: new(big.Int).SetBytes(modBytes),
			E: int(exp),
		}
		return x509.MarshalPKIXPublicKey(pub)
	case algECC:
		var symAlg uint16
		if err := binary.Read(r, binary.BigEndian, &symAlg); err != nil {
			return nil, err
		}
		if symAlg != algNull {
			var skip [4]byte
			_, _ = r.Read(skip[:])
		}
		var scheme uint16
		if err := binary.Read(r, binary.BigEndian, &scheme); err != nil {
			return nil, err
		}
		if scheme != algNull {
			var schemeHash uint16
			_ = binary.Read(r, binary.BigEndian, &schemeHash)
		}
		var curveID, kdf uint16
		if err := binary.Read(r, binary.BigEndian, &curveID); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.BigEndian, &kdf); err != nil {
			return nil, err
		}
		xBytes, err := readSized2B(r)
		if err != nil {
			return nil, err
		}
		yBytes, err := readSized2B(r)
		if err != nil {
			return nil, err
		}
		var curve elliptic.Curve
		coordLen := 32
		switch curveID {
		case eccNISTP256:
			curve = elliptic.P256()
		case eccNISTP384:
			curve = elliptic.P384()
			coordLen = 48
		default:
			return nil, fmt.Errorf("tpm: unsupported ecc curve 0x%04x", curveID)
		}
		uncompressed := make([]byte, 1+2*coordLen)
		uncompressed[0] = 0x04
		xPad := xBytes
		if len(xPad) > coordLen {
			xPad = xPad[len(xPad)-coordLen:]
		}
		yPad := yBytes
		if len(yPad) > coordLen {
			yPad = yPad[len(yPad)-coordLen:]
		}
		copy(uncompressed[1+coordLen-len(xPad):1+coordLen], xPad)
		copy(uncompressed[1+2*coordLen-len(yPad):], yPad)
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
		if err != nil {
			return nil, fmt.Errorf("tpm: parse ecc public key: %w", err)
		}
		return x509.MarshalPKIXPublicKey(pub)
	default:
		return nil, fmt.Errorf("tpm: unsupported public key type 0x%04x", typ)
	}
}

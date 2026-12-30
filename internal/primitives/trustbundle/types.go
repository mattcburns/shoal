// SPDX-License-Identifier: AGPL-3.0-or-later

package trustbundle

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"time"
)

const (
	SchemaURI      = "shoal://schemas/trust_bundle.v1.json"
	SchemaVersion  = 1
	maxBundleBytes = 32 << 20

	LayerBuiltin = "builtin"
	LayerBundle  = "bundle"
	LayerLocal   = "local"

	CategoryTPMCAs     = "tpm_cas"
	CategoryAMDSEV     = "amd_sev"
	CategoryIntelTDX   = "intel_tdx"
	CategoryNVIDIACC   = "nvidia_cc"
	CategoryTDISP      = "tdisp"
	CategorySecureBoot = "secure_boot"
)

var (
	ErrNotFound   = errors.New("trust bundle not found")
	ErrValidation = errors.New("trust bundle validation failed")
)

type Manifest struct {
	Schema        string          `json:"$schema,omitempty"`
	SchemaVersion int             `json:"schema_version"`
	ID            string          `json:"id"`
	Version       string          `json:"version"`
	Description   string          `json:"description,omitempty"`
	ExportedAt    time.Time       `json:"exported_at"`
	Entries       []ManifestEntry `json:"entries"`
}

type ManifestEntry struct {
	Category string `json:"category"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
}

type Info struct {
	ID            string    `json:"id"`
	Version       string    `json:"version"`
	Ref           string    `json:"ref"`
	Filename      string    `json:"filename"`
	ArchiveSHA256 string    `json:"archive_sha256"`
	EntryCount    int       `json:"entry_count"`
	Categories    []string  `json:"categories,omitempty"`
	ExportedAt    time.Time `json:"exported_at"`
	Description   string    `json:"description,omitempty"`
	Layer         string    `json:"layer"`
}

type BundleRecord struct {
	Info     Info     `json:"info"`
	Manifest Manifest `json:"manifest"`
}

type PutFile struct {
	Category      string `json:"category"`
	Path          string `json:"path"`
	Content       string `json:"content,omitempty"`
	ContentBase64 string `json:"content_base64,omitempty"`
}

type PutInput struct {
	ID          string    `json:"id"`
	Version     string    `json:"version"`
	Description string    `json:"description,omitempty"`
	Files       []PutFile `json:"files"`
}

type VerifyResult struct {
	Valid         bool     `json:"valid"`
	ID            string   `json:"id,omitempty"`
	Version       string   `json:"version,omitempty"`
	ArchiveSHA256 string   `json:"archive_sha256,omitempty"`
	EntryCount    int      `json:"entry_count"`
	CertCount     int      `json:"cert_count"`
	JSONCount     int      `json:"json_count"`
	Errors        []string `json:"errors,omitempty"`
}

type TrustMaterial struct {
	BundleIDs        []string
	TPMCAs           *x509.CertPool
	AMDSEV           *x509.CertPool
	IntelTDX         *x509.CertPool
	IntelPCKCRLs     []*x509.RevocationList
	NVIDIACC         *x509.CertPool
	TDISP            *x509.CertPool
	SecureBoot       *x509.CertPool
	AMDMinTCB        json.RawMessage
	IntelTCBInfo     json.RawMessage
	IntelQEIdentity  json.RawMessage
	NVIDIAGolden     json.RawMessage
	SecureBootGolden json.RawMessage
}

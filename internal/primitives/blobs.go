// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

func (k *Kernel) BlobPut(ctx context.Context, jobID, filename string, data []byte, secret bool) (blobstore.Meta, error) {
	if jobID != "" {
		j, err := k.getActiveOrPausedJob(ctx, jobID)
		if err != nil {
			return blobstore.Meta{}, err
		}
		if (secret || bytes.Contains(data, []byte("{{secret:"))) && j.RequireAttestation && !j.Attested {
			return blobstore.Meta{}, fmt.Errorf("%w: job requires attestation before storing secret blobs", ErrPolicyBlocked)
		}
	}
	tmplSecrets := map[string]string{}
	if bytes.Contains(data, []byte("{{secret:")) {
		secret = true
		for _, key := range extractSecretPlaceholders(string(data)) {
			if cred, err := k.secrets.Get(ctx, key); err == nil {
				if cred.Password != "" {
					tmplSecrets[key] = cred.Password
				}
			}
		}
	}
	m, err := k.blobs.Put(ctx, blobstore.PutRequest{
		JobID:           jobID,
		Filename:        filename,
		Data:            data,
		Secret:          secret,
		TemplateSecrets: tmplSecrets,
	})
	if err != nil {
		return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	return m, nil
}

var secretPlaceholderRe = regexp.MustCompile(`\{\{secret:([a-zA-Z0-9._-]+)\}\}`)

func extractSecretPlaceholders(s string) []string {
	matches := secretPlaceholderRe.FindAllStringSubmatch(s, -1)
	var out []string
	for _, m := range matches {
		if len(m) == 2 {
			out = append(out, m[1])
		}
	}
	return out
}

func (k *Kernel) BlobFetch(ctx context.Context, jobID, source, expectedSHA256, filename string) (blobstore.Meta, error) {
	return k.BlobFetchWithOptions(ctx, blobstore.FetchRequest{
		JobID:          jobID,
		Source:         source,
		ExpectedSHA256: expectedSHA256,
		Filename:       filename,
	})
}

func (k *Kernel) BlobFetchWithOptions(ctx context.Context, req blobstore.FetchRequest) (_ blobstore.Meta, retErr error) {
	sp := k.startSpan(req.JobID, "blob.fetch", "CLIENT", map[string]string{"shoal.blob_source": redact.URL(req.Source)})
	defer func() { sp.End(retErr) }()
	var devID string
	if req.JobID != "" {
		j, err := k.getActiveOrPausedJob(ctx, req.JobID)
		if err != nil {
			return blobstore.Meta{}, err
		}
		devID = j.DeviceID
	}
	m, err := k.blobs.Fetch(ctx, req)
	if err != nil {
		observability.IncBlobPull("error")
		if errors.Is(err, blobstore.ErrSwitchStorageForbidden) {
			return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrPolicyBlocked, err)
		}
		return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	observability.IncBlobPull("ok")
	if req.JobID != "" {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    req.JobID,
			Source:   "blob",
			Type:     "blob.fetched",
			Summary:  fmt.Sprintf("resolved artifact %s (%d bytes)", m.Filename, m.SizeBytes),
			Data:     map[string]any{"blob_id": m.ID, "filename": m.Filename, "size_bytes": m.SizeBytes, "source": m.Source, "passthrough": m.Passthrough},
		})
	}
	return m, nil
}

func (k *Kernel) BlobEvict(blobID string) error {
	if err := k.blobs.Evict(blobID); err != nil {
		if errors.Is(err, blobstore.ErrBlobPinned) {
			return fmt.Errorf("%w: %w", ErrLeaseConflict, err)
		}
		if errors.Is(err, blobstore.ErrNotEvictable) {
			return fmt.Errorf("%w: %w", ErrPolicyBlocked, err)
		}
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return nil
}

func (k *Kernel) BlobInspectISO(blobID, readPath string) (*seediso.BaseISOIndex, string, error) {
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	var idx *seediso.BaseISOIndex
	switch {
	case res.ReaderAt != nil:
		idx, err = seediso.IndexReaderAt(res.ReaderAt, res.Meta.SizeBytes, "")
	case res.DiskPath == "":
		idx, err = seediso.IndexReaderAt(bytes.NewReader(res.RAMData), int64(len(res.RAMData)), "")
	default:
		idx, err = seediso.IndexISO(res.DiskPath)
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrValidation, err)
	}
	content := ""
	if strings.TrimSpace(readPath) != "" && (idx.Path != "" || idx.ReaderAt != nil) {
		raw, err := seediso.ReadIndexedFile(idx, readPath, 256<<10)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		content = string(raw)
	}
	return idx, content, nil
}

func (k *Kernel) BlobExpose(ctx context.Context, jobID, blobID, filename string) (string, blobstore.Exposure, error) {
	if _, err := k.getActiveOrPausedJob(ctx, jobID); err != nil {
		return "", blobstore.Exposure{}, err
	}
	exp, err := k.blobs.Expose(jobID, blobID, filename)
	if err != nil {
		return "", blobstore.Exposure{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return k.buildISOURL(exp.RelPath), exp, nil
}

// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// AccountPasswordClient updates one BMC account password.
// Errors must not include the password.
type AccountPasswordClient interface {
	SetAccountPassword(ctx context.Context, accountID, username, password string) error
}

// SetAccountPassword PATCHes AccountService/Accounts/{id}.
// accountID wins when set. Otherwise the account whose UserName matches is used.
func (c *client) SetAccountPassword(ctx context.Context, accountID, username, password string) error {
	path, err := c.accountPath(ctx, accountID, username)
	if err != nil {
		return scrubSecret(err, password)
	}
	body, err := json.Marshal(map[string]string{"Password": password})
	if err != nil {
		return fmt.Errorf("redfish: encode account password")
	}
	resp, err := c.RawRequest(ctx, RawHTTPRequest{
		Method: http.MethodPatch,
		Path:   path,
		Body:   body,
	})
	if err != nil {
		return scrubSecret(err, password)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("redfish: set account password: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *client) accountPath(ctx context.Context, accountID, username string) (string, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID != "" {
		if strings.Contains(accountID, "/") || strings.Contains(accountID, `\`) || accountID == "." || accountID == ".." {
			return "", fmt.Errorf("redfish: invalid account id")
		}
		return "/redfish/v1/AccountService/Accounts/" + url.PathEscape(accountID), nil
	}
	username = strings.TrimSpace(username)
	if username == "" {
		return "", fmt.Errorf("redfish: account id or username is required")
	}
	resp, err := c.RawRequest(ctx, RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/AccountService/Accounts",
	})
	if err != nil {
		return "", fmt.Errorf("redfish: list accounts: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("redfish: list accounts: HTTP %d", resp.StatusCode)
	}
	raw, err := json.Marshal(resp.BodyJSON)
	if err != nil {
		return "", fmt.Errorf("redfish: list accounts")
	}
	var col rfCollection
	if err := json.Unmarshal(raw, &col); err != nil {
		return "", fmt.Errorf("redfish: list accounts")
	}
	for _, member := range col.Members {
		id := strings.TrimSpace(member.ODataID)
		if id == "" {
			continue
		}
		one, err := c.RawRequest(ctx, RawHTTPRequest{Method: http.MethodGet, Path: id})
		if err != nil || one.StatusCode < 200 || one.StatusCode >= 300 {
			continue
		}
		body, _ := json.Marshal(one.BodyJSON)
		var acct struct {
			UserName string `json:"UserName"`
			ODataID  string `json:"@odata.id"`
		}
		if json.Unmarshal(body, &acct) != nil {
			continue
		}
		if acct.UserName == username {
			if acct.ODataID != "" {
				return acct.ODataID, nil
			}
			return id, nil
		}
	}
	return "", fmt.Errorf("redfish: no account matches the current username")
}

var (
	_ AccountPasswordClient = (*client)(nil)
	_ AccountPasswordClient = (*Fake)(nil)
)

func scrubSecret(err error, secret string) error {
	if err == nil || secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return fmt.Errorf("redfish: account update failed")
}

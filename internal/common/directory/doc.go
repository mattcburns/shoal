// SPDX-License-Identifier: AGPL-3.0-or-later

// Package directory defines Shoal's local device-directory abstraction and its
// file-backed and in-memory implementations.
//
// GetDevice and DeleteDevice take a literal id (the primary key returned by
// UpsertDevice or ResolveDeviceID), whereas SetLifecycle and ResolveDeviceID
// accept a serial, name, or id (matching serial first, then name, then id).
package directory

// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package json

import (
	jsonv2 "encoding/json/v2" //nolint:depguard // this package wraps it
	"io"
)

func NewStrictDecoder(reader io.Reader) Decoder {
	return &jsonV2Decoder{reader: reader, opts: jsonv2.RejectUnknownMembers(true)}
}

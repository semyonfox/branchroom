// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package terminal

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"golang.org/x/term"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
)

func Control(r rune) bool {
	return r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r))
}

func text(s string) string {
	return strings.Map(func(r rune) rune {
		if Control(r) {
			return -1
		}
		return r
	}, s)
}

func Printf(format string, args ...any) {
	fmt.Fprint(os.Stdout, text(fmt.Sprintf(format, args...)))
}

func Statusf(format string, args ...any) {
	fmt.Fprint(os.Stderr, text(fmt.Sprintf(format, args...)))
}

func Filter(w io.Writer) io.WriteCloser {
	return transform.NewWriter(w, runes.Remove(runes.Predicate(Control)))
}

// keep patches and raw API responses byte-for-byte when piped
func Copy(src io.Reader, raw bool) error {
	if !raw || term.IsTerminal(int(os.Stdout.Fd())) {
		src = transform.NewReader(src, runes.Remove(runes.Predicate(Control)))
	}
	_, err := io.Copy(os.Stdout, src)
	return err
}

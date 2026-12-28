// SPDX-License-Identifier: MIT

//go:build !windows

package capture

import "lanshare/internal/core"

// Open is only implemented on Windows.
func Open(Options) (core.VideoSource, error) { return nil, ErrUnsupported }

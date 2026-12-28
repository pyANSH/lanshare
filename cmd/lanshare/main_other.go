// SPDX-License-Identifier: MIT

//go:build !windows

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "LANShare for Windows; use the macOS app on Mac")
	os.Exit(1)
}

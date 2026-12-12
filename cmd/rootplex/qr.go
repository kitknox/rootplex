//go:build tailscale || tailcat

package main

import (
	"fmt"

	"github.com/skip2/go-qrcode"
)

func printCode(link string) error {
	code, e := qrcode.New(link, qrcode.Medium)
	if e != nil {
		return e
	}
	fmt.Println(code.ToSmallString(false))
	fmt.Println(link)
	return nil
}

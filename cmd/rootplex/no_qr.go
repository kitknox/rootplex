//go:build !tailscale && !tailcat

package main

import "fmt"

func printCode(link string) error {
	fmt.Println(link)
	return nil
}

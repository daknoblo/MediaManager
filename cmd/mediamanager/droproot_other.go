//go:build !unix

package main

func dropRoot(string) error { return nil }

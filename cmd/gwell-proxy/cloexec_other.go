//go:build !unix

package main

func closeOnExec(int) {}

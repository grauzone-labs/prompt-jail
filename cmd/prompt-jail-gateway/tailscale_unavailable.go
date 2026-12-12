//go:build !ts_omit_logtail || !linux

package main

// tsnet's default logging writes files even with an in-memory node store.
var joinTailscale joinTailnet

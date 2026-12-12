//go:build !ts_omit_logtail || !ts_omit_portmapper || !linux

package main

// Refuse enrollment unless file-backed logging and automatic router port
// mapping have both been compiled out of the Linux gateway.
var joinTailscale tailnetOpener

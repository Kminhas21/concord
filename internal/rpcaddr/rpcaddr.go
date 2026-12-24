// Package rpcaddr holds the default daemon address shared by the concord daemon
// and its hook client, so the RPC endpoint is defined in exactly one place.
package rpcaddr

// Default is the loopback address the daemon listens on, and the address the
// hook client dials, when CONCORD_ADDR is unset. It is loopback because solo/local
// mode is one daemon per machine; hosted mode sets CONCORD_ADDR (ADR-0010).
const Default = "127.0.0.1:8973"

//go:build hoop_upstream_credential

package codec

func init() { declared = append(declared, CapUpstreamCredential) }

//export upstream_credential
func exportUpstreamCredential(conn, ptr, n uint32) uint32 {
	return current().upstreamCredential(conn, borrow(ptr, n))
}

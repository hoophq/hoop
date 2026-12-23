//go:build hoop_upstream_gss

package codec

func init() { declared = append(declared, CapUpstreamGSS) }

//export upstream_gss
func exportUpstreamGSS(conn, ptr, n uint32) uint32 {
	return current().upstreamGSS(conn, borrow(ptr, n))
}

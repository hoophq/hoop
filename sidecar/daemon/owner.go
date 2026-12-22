package daemon

// CapabilityOwner means this build decodes the top-level owner.
const CapabilityOwner = "owner"

// ServeOwner returns cfg naming owner for a build that decodes the key, and
// naming none for any other: an older build refuses a whole document over a
// key it does not declare. The stored value never goes out: the owner is the
// control plane's to name.
func ServeOwner(cfg Config, owner string, hs Handshake) Config {
	cfg.Owner = ""

	if owner != "" && hs.grants(CapabilityOwner, capabilitySince()) {
		cfg.Owner = owner
	}

	return cfg
}

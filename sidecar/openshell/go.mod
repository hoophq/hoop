// The NVIDIA OpenShell Supervisor Middleware engine. Nested so the private
// github.com/hoophq/hoop-openshell module stays out of the sidecar root module,
// which depends on libhoop alone.
module github.com/hoophq/hoop/sidecar/openshell

go 1.26.10

require (
	github.com/hoophq/hoop/sidecar v0.0.0
	github.com/hoophq/hoop/sidecar/pii/alcatraz v0.0.0
	github.com/hoophq/libhoop v0.0.0-20261126191547-f1c84d5799f6
	github.com/hoophq/hoop-openshell v0.1.0
	gopkg.in/yaml.v3 v3.0.1
)

replace (
	github.com/hoophq/hoop/sidecar => ..
	github.com/hoophq/hoop/sidecar/pii/alcatraz => ../pii/alcatraz
)

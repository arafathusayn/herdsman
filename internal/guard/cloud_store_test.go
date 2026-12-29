package guard

import "testing"

// The packages of the Cloud's stored things own their ports. The store meets
// them, and does not know the daemon.
func TestTheCloudsStoreIsAnAdapter(t *testing.T) {
	importsOnly(t, "cloud/id")
	for _, core := range []string{"graph", "audit", "operation", "receipt"} {
		importsOnly(t, "cloud/"+core, "internal/cloud/id")
	}
	domains := []string{"internal/cloud/id", "internal/cloud/graph", "internal/cloud/audit", "internal/cloud/operation", "internal/cloud/receipt"}
	importsOnly(t, "cloud/change", domains...)
	importsOnly(t, "cloud/sqlite", append(domains, "internal/cloud/access", "internal/cloud/change", "internal/cloud/clients", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/figures", "internal/cloud/grants", "internal/cloud/ontology", "internal/cloud/people", "internal/cloud/projects", "internal/cloud/usage", "internal/sqlitefile")...)
}

package schemas

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

func TestDiffSuppressClusterPrefix(t *testing.T) {
	tests := []struct {
		name     string
		old, new string
		want     bool
	}{
		{name: "identical", old: "10.244.244.0/28", new: "10.244.244.0/28", want: true},
		// A cluster created before the controller normalized, under the old
		// provider default, compared against the new default.
		{name: "stored old default vs new default", old: "10.244.244.2/28", new: "10.244.244.0/28", want: true},
		// The controller normalized what the configuration sent.
		{name: "normalized by the controller", old: "10.1.1.200/29", new: "10.1.1.201/29", want: true},
		// A network that does not start at .0 is its own network.
		{name: "different network, same third octet", old: "10.1.1.0/28", new: "10.1.1.16/28", want: false},
		{name: "IPv6 is never suppressed", old: "fd00::/64", new: "fd00::1/64", want: false},
		{name: "different network", old: "10.244.244.0/28", new: "10.244.245.0/28", want: false},
		{name: "different mask", old: "10.244.244.0/28", new: "10.244.244.0/24", want: false},
		{name: "unset in configuration", old: "10.244.244.0/28", new: "", want: false},
		{name: "not yet created", old: "", new: "10.244.244.0/28", want: false},
		{name: "unparsable", old: "garbage", new: "10.244.244.0/28", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := diffSuppressClusterPrefix("cluster_prefix", tt.old, tt.new, nil); got != tt.want {
				t.Errorf("diffSuppressClusterPrefix(%q, %q) = %v, want %v", tt.old, tt.new, got, tt.want)
			}
		})
	}
}

// Both cluster resources must carry the suppression, and the edge-node
// cluster default must be the network the controller stores.
func TestClusterPrefixSchemas(t *testing.T) {
	for name, s := range map[string]*schema.Schema{
		"zedcloud_edgenode_cluster":   ClusterSchema()["cluster_prefix"],
		"zedcloud_kubernetes_cluster": ZksInstanceSchema()["cluster_prefix"],
	} {
		if s.DiffSuppressFunc == nil {
			t.Errorf("%s.cluster_prefix has no DiffSuppressFunc", name)
		}
	}
	if got := ClusterSchema()["cluster_prefix"].Default; got != "10.244.244.0/28" {
		t.Errorf("zedcloud_edgenode_cluster.cluster_prefix default = %v, want 10.244.244.0/28", got)
	}
}

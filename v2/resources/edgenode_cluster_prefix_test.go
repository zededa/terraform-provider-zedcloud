// Copyright (c) Zededa, Inc.
// SPDX-License-Identifier: Apache-2.0

package resources

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/zededa/terraform-provider-zedcloud/v2/schemas"
)

// ENG-3196: the controller now stores a cluster prefix normalized to the
// network it names (host bits cleared), and the provider default moved from
// 10.244.244.2/28 to 10.244.244.0/28. Neither may leave a cluster with a plan
// that never goes clean.
func TestEdgeNodeCluster_ClusterPrefixDiff(t *testing.T) {
	tests := []struct {
		name     string
		stored   string // what the controller returned on read
		config   string // "" means cluster_prefix is not set in the configuration
		wantDiff bool
	}{
		{name: "new cluster, prefix unset", stored: "10.244.244.0/28"},
		// Created before the change, under the old default.
		{name: "old cluster, prefix unset", stored: "10.244.244.2/28"},
		{name: "old default written explicitly", stored: "10.244.244.0/28", config: "10.244.244.2/28"},
		{name: "normalized by the controller", stored: "10.1.1.200/29", config: "10.1.1.201/29"},
		{name: "network not on .0 is still a diff", stored: "10.1.1.0/28", config: "10.1.1.16/28", wantDiff: true},
		{name: "different network is still a diff", stored: "10.244.244.0/28", config: "10.1.1.0/28", wantDiff: true},
		{name: "different mask is still a diff", stored: "10.244.244.0/28", config: "10.244.244.0/24", wantDiff: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clusterPrefixDiff(t, schemas.ClusterSchema(), tt.stored, tt.config)
			if (got != nil) != tt.wantDiff {
				t.Errorf("cluster_prefix diff = %v, want diff: %v", describePrefixDiff(got), tt.wantDiff)
			}
		})
	}

	// NEGATIVE CONTROL: without the suppression the controller's normalized
	// value must show up as a change, or the assertions above prove nothing.
	t.Run("negative control: no DiffSuppressFunc brings the diff back", func(t *testing.T) {
		broken := schemas.ClusterSchema()
		s := *broken["cluster_prefix"]
		s.DiffSuppressFunc = nil
		broken["cluster_prefix"] = &s
		if clusterPrefixDiff(t, broken, "10.1.1.200/29", "10.1.1.201/29") == nil {
			t.Fatal("negative control produced no diff; the test is not measuring the suppression")
		}
	})
}

func clusterPrefixDiff(t *testing.T, clusterSchema map[string]*schema.Schema,
	stored, config string,
) *terraform.ResourceAttrDiff {
	t.Helper()
	state := &terraform.InstanceState{
		ID: "cid",
		Attributes: map[string]string{
			"id":             "cid",
			"name":           "c1",
			"project_id":     "pid",
			"cluster_prefix": stored,
		},
	}
	raw := map[string]interface{}{"name": "c1", "project_id": "pid"}
	if config != "" {
		raw["cluster_prefix"] = config
	}
	r := &schema.Resource{Schema: clusterSchema}
	diff, err := r.Diff(context.Background(), state, terraform.NewResourceConfigRaw(raw), nil)
	if err != nil {
		t.Fatalf("computing diff: %s", err)
	}
	if diff == nil {
		return nil
	}
	return diff.Attributes["cluster_prefix"]
}

func describePrefixDiff(d *terraform.ResourceAttrDiff) string {
	if d == nil {
		return "none"
	}
	return d.Old + " -> " + d.New
}

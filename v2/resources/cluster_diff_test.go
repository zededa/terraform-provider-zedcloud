// Copyright (c) Zededa, Inc.
// SPDX-License-Identifier: Apache-2.0

package resources

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/zededa/terraform-provider-zedcloud/v2/models"
	"github.com/zededa/terraform-provider-zedcloud/v2/schemas"
)

// ENG-2764 regression coverage.
//
// A cluster that was created without `title` used to be planned for update on
// every apply: the controller fills title with the cluster name, so config and
// state never matched. (cluster_prefix had the same problem and is fixed
// separately, see ENG-3196; it stays in the test as a guard.) The spurious cluster
// update bumps the versions of the member nodes, and node updates running in the
// same apply then fail with HTTP 409 "Version mismatch".

// clusterScalarSchema is the part of the cluster schema under test. The nested
// `nodes` set is left out on purpose: it is not involved and would need
// hash-keyed state.
func clusterScalarSchema() map[string]*schema.Schema {
	full := schemas.ClusterSchema()
	return map[string]*schema.Schema{
		"name":           full["name"],
		"title":          full["title"],
		"cluster_prefix": full["cluster_prefix"],
	}
}

func clusterScalarDiff(t *testing.T, sch map[string]*schema.Schema, state map[string]string, cfg map[string]interface{}) []string {
	t.Helper()
	r := &schema.Resource{Schema: sch}
	diff, err := r.Diff(context.Background(),
		&terraform.InstanceState{ID: "c1", Attributes: state},
		terraform.NewResourceConfigRaw(cfg), nil)
	if err != nil {
		t.Fatalf("computing diff: %s", err)
	}
	var got []string
	if diff != nil {
		for k := range diff.Attributes {
			got = append(got, k)
		}
	}
	return got
}

func TestCluster_ControllerFilledFieldsProduceNoDiff(t *testing.T) {
	// What the controller returns for a cluster created with only `name`.
	state := map[string]string{
		"id":             "c1",
		"name":           "eng2764_edge_cluster",
		"title":          "eng2764_edge_cluster",
		"cluster_prefix": "10.244.244.0/28",
	}
	cfg := map[string]interface{}{"name": "eng2764_edge_cluster"}

	t.Run("fixed schema plans nothing", func(t *testing.T) {
		if got := clusterScalarDiff(t, clusterScalarSchema(), state, cfg); len(got) != 0 {
			t.Errorf("ENG-2764 regression: unchanged cluster plans changes to %v", got)
		}
	})

	t.Run("explicit equivalent prefix plans nothing", func(t *testing.T) {
		c := map[string]interface{}{"name": "eng2764_edge_cluster", "cluster_prefix": "10.244.244.2/28"}
		if got := clusterScalarDiff(t, clusterScalarSchema(), state, c); len(got) != 0 {
			t.Errorf("equivalent CIDR planned as a change: %v", got)
		}
	})

	t.Run("a different prefix is still a change", func(t *testing.T) {
		c := map[string]interface{}{"name": "eng2764_edge_cluster", "cluster_prefix": "10.244.245.0/28"}
		got := clusterScalarDiff(t, clusterScalarSchema(), state, c)
		if len(got) != 1 || got[0] != "cluster_prefix" {
			t.Errorf("want a cluster_prefix diff, got %v", got)
		}
	})

	t.Run("a changed title is still a change", func(t *testing.T) {
		c := map[string]interface{}{"name": "eng2764_edge_cluster", "title": "new title"}
		got := clusterScalarDiff(t, clusterScalarSchema(), state, c)
		if len(got) != 1 || got[0] != "title" {
			t.Errorf("want a title diff, got %v", got)
		}
	})

	// NEGATIVE CONTROL: with the old schema the diff must come back, otherwise
	// the assertions above measure nothing.
	t.Run("negative control: old schema reproduces the diff", func(t *testing.T) {
		old := clusterScalarSchema()
		title := *old["title"]
		title.Computed = false
		old["title"] = &title

		got := clusterScalarDiff(t, old, state, cfg)
		if len(got) != 1 || got[0] != "title" {
			t.Fatalf("negative control expected a title diff, got %v", got)
		}
	})
}

type fakeResponder struct{ payload *models.ZsrvResponse }

func (f fakeResponder) GetPayload() *models.ZsrvResponse { return f.payload }
func (f fakeResponder) String() string                   { return "fake" }

func TestIsVersionMismatch(t *testing.T) {
	cases := []struct {
		name string
		in   interface{}
		want bool
	}{
		{"http 409", fakeResponder{&models.ZsrvResponse{HTTPStatusCode: 409}}, true},
		{"message", fakeResponder{&models.ZsrvResponse{HTTPStatusMsg: "Version mismatch"}}, true},
		{"other status", fakeResponder{&models.ZsrvResponse{HTTPStatusCode: 400}}, false},
		{"nil payload", fakeResponder{}, false},
		{"not a responder", "boom", false},
	}
	for _, c := range cases {
		if got := isVersionMismatch(c.in); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

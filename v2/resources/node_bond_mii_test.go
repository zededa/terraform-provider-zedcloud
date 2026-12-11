package resources

import (
	"context"
	"strconv"
	"testing"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// The bond_adapter diff suppression compared ARP but not MII, so changing a
// bond's mii interval planned nothing and never reached the controller. Found
// when the node acceptance test moved from arp to mii (ENG-2879).
func TestNodeResource_BondAdapterMII_Diff(t *testing.T) {
	bondConfig := func(miiInterval int) map[string]interface{} {
		return map[string]interface{}{
			"logical_label":     "lag-test-01",
			"bond_mode":         "BOND_MODE_802_3AD",
			"lacp_rate":         "LACP_RATE_FAST",
			"lower_layer_names": []interface{}{"eth0", "eth2"},
			"mii":               []interface{}{map[string]interface{}{"interval": miiInterval}},
			"interface": []interface{}{
				map[string]interface{}{
					"intfname":   "lag-test-01",
					"intf_usage": "ADAPTER_USAGE_MANAGEMENT",
					"netname":    "defaultIPv4-net",
					"netid":      "49972e18-a905-4740-938e-fd283b084257",
					"net_dhcp":   "NETWORK_DHCP_TYPE_CLIENT",
				},
			},
		}
	}
	diffFor := func(t *testing.T, stored, configured int) *terraform.InstanceDiff {
		t.Helper()
		state := nodeStateWithBondAdapter()
		state.Attributes["bond_adapter.0.mii.#"] = "1"
		state.Attributes["bond_adapter.0.mii.0.interval"] = strconv.Itoa(stored)
		state.Attributes["bond_adapter.0.mii.0.updelay"] = "0"
		state.Attributes["bond_adapter.0.mii.0.downdelay"] = "0"
		state.RawConfig = cty.ObjectVal(map[string]cty.Value{
			"bond_adapter": cty.ListVal([]cty.Value{
				cty.ObjectVal(map[string]cty.Value{"logical_label": cty.StringVal("lag-test-01")}),
			}),
		})
		config := terraform.NewResourceConfigRaw(map[string]interface{}{
			"name":  "lag-device",
			"title": "lag-device",
			"interfaces": []interface{}{
				map[string]interface{}{"intfname": "eth0", "intf_usage": "ADAPTER_USAGE_BOND_MEMBER"},
				map[string]interface{}{"intfname": "eth2", "intf_usage": "ADAPTER_USAGE_BOND_MEMBER"},
			},
			"bond_adapter": []interface{}{bondConfig(configured)},
		})
		diff, err := NodeResource().Diff(context.Background(), state, config, nil)
		if err != nil {
			t.Fatalf("diff error: %s", err)
		}
		return diff
	}

	t.Run("changed interval is planned", func(t *testing.T) {
		if keys := diffKeysWithPrefix(diffFor(t, 1, 2), "bond_adapter"); len(keys) == 0 {
			t.Error("mii interval 1 -> 2 produced no bond_adapter diff")
		}
	})
	t.Run("unchanged interval is not", func(t *testing.T) {
		if keys := diffKeysWithPrefix(diffFor(t, 1, 1), "bond_adapter"); len(keys) > 0 {
			t.Errorf("unchanged mii produced bond_adapter diff keys: %v", keys)
		}
	})
}

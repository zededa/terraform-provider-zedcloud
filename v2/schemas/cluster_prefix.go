package schemas

import (
	"fmt"
	"net"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// normalizeClusterPrefix returns the form the controller stores a cluster
// prefix in: the first three octets, a zero fourth octet, and the mask
// (ENG-3196). The controller derives node and witness addresses from the
// first three octets only, so 10.244.244.2/28 and 10.244.244.0/28 - or
// 10.1.1.16/28 and 10.1.1.0/28 - describe the same cluster network.
func normalizeClusterPrefix(prefix string) (string, bool) {
	ip, ipNet, err := net.ParseCIDR(prefix)
	if err != nil {
		return "", false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return "", false
	}
	ones, _ := ipNet.Mask.Size()
	return fmt.Sprintf("%d.%d.%d.0/%d", ip4[0], ip4[1], ip4[2], ones), true
}

// diffSuppressClusterPrefix suppresses a cluster_prefix diff between two
// spellings of the same cluster network.
//
// The controller normalizes the prefix on create, so a configuration that says
// 10.244.244.2/28 (the provider's old default) or 10.1.1.16/28 reads back as
// 10.244.244.0/28 or 10.1.1.0/28. Clusters created before that keep the value
// they were stored with, so the new default 10.244.244.0/28 must also match a
// stored 10.244.244.2/28. Either way the cluster is the same and the
// controller would accept the update without changing anything, so there is
// nothing to plan. A different network or mask is still a diff.
func diffSuppressClusterPrefix(_, oldValue, newValue string, _ *schema.ResourceData) bool {
	if oldValue == newValue {
		return true
	}
	oldNorm, okOld := normalizeClusterPrefix(oldValue)
	newNorm, okNew := normalizeClusterPrefix(newValue)
	return okOld && okNew && oldNorm == newNorm
}

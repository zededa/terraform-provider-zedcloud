# Three virtual EVE nodes and a cluster on a local zedcloud

Test bed for `zedcloud_edgenode_cluster` against the local zedcloud (minikube,
`sre-helm/tools/zedcloud-local`). It creates a project, brand, model and
network, three edge nodes backed by virtual EVE nodes
([terraform-provider-zedamigo](https://github.com/andrei-zededa/terraform-provider-zedamigo),
macOS with vfkit), and a cluster of those three nodes. The controller accepts
clusters of 1 or 3 nodes only.

It was written to reproduce ENG-2764 (spurious cluster diff that ends in
`409 Version mismatch` on the member nodes) and is meant to be reused for
anything that needs a real cluster. The cluster leaves `title` and
`cluster_prefix` unset on purpose.

## Prerequisites

- Local zedcloud reachable from the host, with the minikube tunnel running.
- `terraform-provider-zedamigo` installed in `~/.terraform.d/plugins`.
- The provider build under test, see `dev.tfrc.example`.
- The virtual machines reach the controller through the host. The tunnel only
  listens on `127.0.0.1`, so add an alias and run the forwarder:

  ```
  sudo ifconfig lo0 alias 192.168.169.100/32
  sudo python3 forward443.py
  ```

## Variables

Put them in `terraform.tfvars` (ignored by git) or pass them with `-var`.

| Variable | Meaning |
|---|---|
| `zedcloud_url` | Controller host, e.g. `zedcloud.local.zededa.net` |
| `zedcloud_token` | API token |
| `onboarding_key` | Generic onboarding key of the local cluster |
| `tls_ca_file` | Path to `zededa-root-ca1.pem` in sre-helm |
| `authorized_keys_file` | Public key for root login on the nodes (default `~/.ssh/id_ed25519.pub`) |
| `name_prefix` | Prefix for everything created (default `tfcluster`) |
| `node_title` | Title of node 1. Change it to trigger a node update |

## Run

```
cp dev.tfrc.example dev.tfrc    # adjust the paths
export TF_CLI_CONFIG_FILE=$PWD/dev.tfrc
terraform init

# 1. Nodes and virtual machines first. The cluster can only be created once
#    the nodes are onboarded.
terraform apply \
  -target=zedamigo_edge_node.vm -target=zedamigo_edge_node.vm2 -target=zedamigo_edge_node.vm3 \
  -target=zedcloud_edgenode.n1 -target=zedcloud_edgenode.n2 -target=zedcloud_edgenode.n3

# 2. Wait until the three nodes show as online in the controller, then:
terraform apply
```

If a node does not onboard, check `/run/diag.out` on it (ssh to the forwarded
port of its virtual machine as root). The controller stores the onboarding key
when a node is created, so a wrong key means recreating that node:
`terraform apply -replace=zedcloud_edgenode.n1`.

Install the zedamigo resources one node at a time if several installs in
parallel fail with `Invalid virtual machine`.

## Check for ENG-2764

```
terraform plan -target=zedcloud_edgenode_cluster.c   # expect: No changes
terraform apply -var node_title=changed              # expect: no 409
```

With the bug present the plan shows `title = "<name>" -> null` on the cluster,
and the apply fails with `409 Version mismatch` on the member nodes.

Nodes 2 and 3 also show an unrelated `net_dhcp` diff on every plan, because
the config does not set it.

## Clean up

```
terraform destroy
```

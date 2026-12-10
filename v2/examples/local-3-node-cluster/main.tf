terraform {
  required_providers {
    zedcloud = { source = "zededa/zedcloud" }
    zedamigo = { source = "localhost/andrei-zededa/zedamigo" }
  }
}
variable "zedcloud_url" {
  description = "Controller host name without scheme, e.g. zedcloud.local.zededa.net"
  type        = string
}

variable "zedcloud_token" {
  description = "API token for the controller"
  type        = string
  sensitive   = true
}

variable "onboarding_key" {
  description = "Onboarding key accepted by the controller (generic key of the local cluster)"
  type        = string
  sensitive   = true
}

variable "name_prefix" {
  description = "Prefix for the names of everything this config creates"
  type        = string
  default     = "tfcluster"
}

variable "node_title" {
  description = "Title of the first member node. Change it to trigger a node update."
  type        = string
  default     = "node-title-v1"
}

provider "zedcloud" {
  zedcloud_url   = "https://${var.zedcloud_url}"
  zedcloud_token = var.zedcloud_token
}

resource "zedcloud_project" "p" {
  name  = "${var.name_prefix}-project"
  title = "${var.name_prefix}-project"
  type  = "TAG_TYPE_PROJECT"
  tag_level_settings {
    flow_log_transmission = "NETWORK_INSTANCE_FLOW_LOG_TRANSMISSION_DISABLED"
    interface_ordering    = "INTERFACE_ORDERING_DISABLED"
  }
}

resource "zedcloud_brand" "b" {
  name        = "${var.name_prefix}-qemu"
  title       = "QEMU"
  description = "qemu"
  origin_type = "ORIGIN_LOCAL"
}

resource "zedcloud_model" "m" {
  brand_id    = zedcloud_brand.b.id
  name        = "${var.name_prefix}-model"
  title       = "${var.name_prefix}-model"
  type        = "AMD64"
  origin_type = "ORIGIN_LOCAL"
  state       = "SYS_MODEL_STATE_ACTIVE"
  attr = {
    memory  = "8G"
    storage = "100G"
    Cpus    = "4"
  }
  io_member_list {
    ztype     = "IO_TYPE_ETH"
    phylabel  = "firstEth"
    usage     = "ADAPTER_USAGE_MANAGEMENT"
    assigngrp = "eth0"
    phyaddrs = {
      Ifname  = "eth0"
      PciLong = "0000:02:00.0"
    }
    logicallabel = "ethernet0"
    usage_policy = {
      FreeUplink = true
    }
    cost = 0
  }
  depends_on = [
    zedcloud_brand.b
  ]
}


resource "zedcloud_edgenode" "n1" {
  onboarding_key = var.onboarding_key
  serialno       = zedamigo_installed_edge_node.n.soft_serial
  name           = "${var.name_prefix}-node-1"
  title          = var.node_title
  model_id       = zedcloud_model.m.id
  project_id     = zedcloud_project.p.id
  admin_state    = "ADMIN_STATE_ACTIVE"
  interfaces {
    cost       = 0
    intf_usage = "ADAPTER_USAGE_MANAGEMENT"
    intfname   = "ethernet0"
    netname    = zedcloud_network.net.name
  }
}

# Created once all three nodes are onboarded (see README.md). Leave title and
# cluster_prefix out on purpose: the controller fills them in, and the config
# must plan clean afterwards (ENG-2764).
resource "zedcloud_edgenode_cluster" "c" {
  name       = "${var.name_prefix}_edge_cluster"
  project_id = zedcloud_project.p.id
  # The controller accepts clusters of 1 or 3 nodes only.
  dynamic "nodes" {
    for_each = [
      zedcloud_edgenode.n1.id,
      zedcloud_edgenode.n2.id,
      zedcloud_edgenode.n3.id,
    ]
    content {
      id                = nodes.value
      cluster_interface = "ethernet0"
    }
  }
}

resource "zedcloud_network" "net" {
  name       = "${var.name_prefix}-net"
  title      = "${var.name_prefix}-net"
  kind       = "NETWORK_KIND_V4"
  project_id = zedcloud_project.p.id
  ip {
    dhcp = "NETWORK_DHCP_TYPE_CLIENT"
  }
}

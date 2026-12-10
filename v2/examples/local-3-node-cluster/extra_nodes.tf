
resource "zedamigo_disk_image" "disk2" {
  name    = "${var.name_prefix}_empty_disk_2"
  size_mb = 40000
}

resource "zedamigo_installed_edge_node" "n2" {
  name            = "${var.name_prefix}_installed_2"
  serial_no       = "1234567892"
  installer_iso   = zedamigo_eve_installer.i.filename
  disk_image_base = zedamigo_disk_image.disk2.filename
}

resource "zedamigo_edge_node" "vm2" {
  name            = "${var.name_prefix}_vm_2"
  cpus            = 2
  mem             = "4G"
  serial_no       = zedamigo_installed_edge_node.n2.serial_no
  disk_image_base = zedamigo_installed_edge_node.n2.disk_image
  ovmf_vars_src   = zedamigo_installed_edge_node.n2.ovmf_vars
}

resource "zedcloud_edgenode" "n2" {
  onboarding_key = var.onboarding_key
  serialno       = zedamigo_installed_edge_node.n2.soft_serial
  name           = "${var.name_prefix}-node-2"
  title          = "node-2-title"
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

resource "zedamigo_disk_image" "disk3" {
  name    = "${var.name_prefix}_empty_disk_3"
  size_mb = 40000
}

resource "zedamigo_installed_edge_node" "n3" {
  name            = "${var.name_prefix}_installed_3"
  serial_no       = "1234567893"
  installer_iso   = zedamigo_eve_installer.i.filename
  disk_image_base = zedamigo_disk_image.disk3.filename
}

resource "zedamigo_edge_node" "vm3" {
  name            = "${var.name_prefix}_vm_3"
  cpus            = 2
  mem             = "4G"
  serial_no       = zedamigo_installed_edge_node.n3.serial_no
  disk_image_base = zedamigo_installed_edge_node.n3.disk_image
  ovmf_vars_src   = zedamigo_installed_edge_node.n3.ovmf_vars
}

resource "zedcloud_edgenode" "n3" {
  onboarding_key = var.onboarding_key
  serialno       = zedamigo_installed_edge_node.n3.soft_serial
  name           = "${var.name_prefix}-node-3"
  title          = "node-3-title"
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

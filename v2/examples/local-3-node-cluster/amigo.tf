provider "zedamigo" {}

variable "authorized_keys_file" {
  description = "Public SSH key installed on the virtual EVE nodes (root login, for debugging)"
  type        = string
  default     = "~/.ssh/id_ed25519.pub"
}

variable "tls_ca_file" {
  description = "Root CA of the local controller (zededa-root-ca1.pem in sre-helm)"
  type        = string
}

variable "controller_host" {
  description = "Controller host name the EVE nodes connect to"
  type        = string
  default     = "zedcloud.local.zededa.net"
}

variable "controller_ip" {
  description = "Address the virtual machines use to reach the controller (see README.md)"
  type        = string
  default     = "192.168.169.100"
}

resource "zedamigo_disk_image" "empty_disk" {
  name    = "${var.name_prefix}_empty_disk"
  size_mb = 40000
}

resource "zedamigo_eve_installer" "i" {
  name              = "EVE-OS_${var.name_prefix}_k_arm64"
  tag               = "17.0.0-lts-k-arm64"
  cluster           = var.controller_host
  additional_hosts  = "${var.controller_ip} ${var.controller_host} ${replace(var.controller_host, "zedcloud.", "zedcontrol.")}\n"
  authorized_keys   = file(pathexpand(var.authorized_keys_file))
  tls_ca            = file(pathexpand(var.tls_ca_file))
  object_signing_ca = file(pathexpand(var.tls_ca_file))
  grub_cfg          = <<-EOT
    set_getty
    set_global dom0_extra_args "$dom0_extra_args console=hvc0 hv_console=hvc0 dom0_console=hvc0"
  EOT
}

resource "zedamigo_installed_edge_node" "n" {
  name            = "${var.name_prefix}_installed"
  serial_no       = "1234567890"
  installer_iso   = zedamigo_eve_installer.i.filename
  disk_image_base = zedamigo_disk_image.empty_disk.filename
}

resource "zedamigo_edge_node" "vm" {
  name            = "${var.name_prefix}_vm"
  cpus            = 4
  mem             = "8G"
  serial_no       = zedamigo_installed_edge_node.n.serial_no
  disk_image_base = zedamigo_installed_edge_node.n.disk_image
  ovmf_vars_src   = zedamigo_installed_edge_node.n.ovmf_vars
}

#!/bin/bash

shopt -s inherit_errexit

shoal_job_id() {
  jq -r '.job.job_id // .job_id // empty'
}

shoal_guest_first_disk() {
  local job="$1"
  shoal guest exec -job "$job" -- sh -ceu "lsblk -dnbo PATH,SIZE,TYPE | awk '{if (\$3 == \"disk\") print \$1}' | head -n1" \
    | jq -r '.response.stdout' | tr -d '\r' | awk 'NF{print; exit}'
}

shoal_inspect_device() {
  local dev="$1"
  local system="$2"
  local bmc="$3"
  local job
  job="$(shoal job start -device "$dev" -system-id "$system" -bmc-url "$bmc" -json | shoal_job_id)"
  if [[ -z "$job" || "$job" == "null" ]]; then
    echo "error: inspect job start failed for ${dev}" >&2
    return 1
  fi
  shoal redfish map -job "$job" >/dev/null
  shoal verify bmc-hygiene -job "$job" | jq -e '.assertion.passed == true' >/dev/null
  shoal job complete -job "$job" -summary "inspect ${dev}" | jq -e '.state == "completed"' >/dev/null
  printf '%s\n' "$job"
}

shoal_stage_oci_tar() {
  local job="$1"
  local image="$2"
  local tar_path="$3"
  docker save "$image" -o "$tar_path"
  shoal blob put -job "$job" -name mock_hw_tool.tar -file "$tar_path" | jq -r '.blob.blob_id'
}

shoal_provision_ubuntu() {
  local node="$1"
  local host="$2"
  local serial="$3"
  local transport="$4"
  local pubkey="$5"
  local files_dir="$6"
  local bmc="$7"
  local secure_boot="${8:-false}"
  local attest_policy="${9:-}"
  local net_mode="${10:-}"
  local net_addr="${11:-}"
  local net_gw="${12:-}"

  local start_json job os_blob seed_blob target_disk
  start_json="$(shoal job start \
    -device "$node" \
    -system-id "$node" \
    -bmc-url "$bmc" \
    -serial-target "$serial" \
    -intent "provision ubuntu ${host}" \
    -allow-disruptive \
    -allow-destructive)"
  job="$(echo "$start_json" | shoal_job_id)"
  if [[ -z "$job" || "$job" == "null" ]]; then
    echo "error: ubuntu job start failed: ${start_json}" >&2
    return 1
  fi
  trap 'shoal job cancel -job "'"$job"'" -reason "os-provision cleanup" >/dev/null 2>&1 || true' RETURN

  if [[ "$secure_boot" == "true" ]]; then
    shoal redfish secure-boot -job "$job" -action enable >/dev/null
  fi

  os_blob="$(shoal blob fetch -job "$job" -source ubuntu-24.04-cloudimg-amd64.raw.gz | jq -r '.blob.blob_id')"
  seed_blob="$(shoal blob put -job "$job" -name seed-cidata.sh -file "${files_dir}/seed-cidata.sh" | jq -r '.blob.blob_id')"

  if [[ "$transport" == "sol" ]]; then
    if ! shoal guest boot-live -job "$job" -transport sol -timeout 5m \
      -overlay "images/os.raw.gz=${os_blob}" \
      -overlay "shoal/seed_cidata.sh=${seed_blob}" >/dev/null; then
      echo "error: ubuntu guest boot-live failed for ${node}" >&2
      return 1
    fi
  else
    local -a boot_args=(-job "$job" -transport "$transport" -timeout 5m -overlay "shoal/seed_cidata.sh=${seed_blob}")
    if [[ -n "$net_mode" ]]; then
      boot_args+=(-net-mode "$net_mode")
    fi
    if [[ -n "$net_addr" ]]; then
      boot_args+=(-net-addr "$net_addr")
    fi
    if [[ -n "$net_gw" ]]; then
      boot_args+=(-net-gw "$net_gw")
    fi
    if ! shoal guest boot-live "${boot_args[@]}" >/dev/null; then
      echo "error: ubuntu guest boot-live failed for ${node}" >&2
      return 1
    fi
  fi

  if [[ -n "$attest_policy" ]]; then
    shoal attest tpm -job "$job" -policy "$attest_policy" -pcr-bank sha256 | jq -e '.receipt.passed == true' >/dev/null
  fi

  target_disk="$(shoal_guest_first_disk "$job")"
  if [[ -z "$target_disk" || "$target_disk" == "null" ]]; then
    echo "error: ubuntu target disk not detected" >&2
    return 1
  fi

  if [[ "$transport" == "sol" ]]; then
    shoal guest stream-image -job "$job" -src /cdrom/images/os.raw.gz -dst "$target_disk" >/dev/null
  else
    shoal guest stream-image -job "$job" -src "blob:${os_blob}" -dst "$target_disk" >/dev/null
  fi

  shoal guest exec -job "$job" -- sh "/cdrom/shoal/seed_cidata.sh" "$target_disk" >/dev/null

  local meta user
  meta="$(mktemp /tmp/shoal-ubuntu-meta-XXXXXX)"
  user="$(mktemp /tmp/shoal-ubuntu-user-XXXXXX)"
  cat >"$meta" <<EOF
instance-id: ${host}
local-hostname: ${host}
EOF
  cat >"$user" <<EOF
#cloud-config
hostname: ${host}
manage_etc_hosts: true
users:
  - name: ubuntu
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys:
      - "${pubkey}"
runcmd:
  - [sh, -c, "echo 'SHOAL_CLOUD_INIT_DONE' > /dev/ttyS0 || true"]
EOF
  shoal guest put-file -job "$job" -path /mnt/cidata/meta-data -file "$meta" >/dev/null
  shoal guest put-file -job "$job" -path /mnt/cidata/user-data -file "$user" >/dev/null
  shoal guest put-file -job "$job" -path /mnt/cidata/network-config -file "${files_dir}/ubuntu-network-config.yaml" >/dev/null
  rm -f "$meta" "$user"

  shoal verify inband -job "$job" \
    -check "gpt_or_mbr:${target_disk}" \
    -check "partlabel_exists:cidata" \
    -check "file_exists:/mnt/cidata/user-data" | jq -e '.assertion.passed == true' >/dev/null
  if [[ "$secure_boot" == "true" ]]; then
    shoal verify inband -job "$job" -check secure_boot_state:enabled | jq -e '.assertion.passed == true' >/dev/null
  fi
  shoal guest exec -job "$job" -- sh -ceu 'sync && umount /mnt/cidata && sync' >/dev/null
  shoal media eject -job "$job" >/dev/null
  shoal redfish power -job "$job" -reset ForceRestart >/dev/null
  shoal console expect -job "$job" -pattern "${host} login:" -error-pattern "Kernel panic" -timeout 5m >/dev/null
  shoal verify boot-evidence -job "$job" -sol-pattern "${host} login:" | jq -e '.assertion.passed == true' >/dev/null
  shoal verify bmc-hygiene -job "$job" | jq -e '.assertion.passed == true' >/dev/null
  shoal job complete -job "$job" -summary "ubuntu ${host} provisioned" | jq -e '.state == "completed" and .receipt != null' >/dev/null
  trap - RETURN
  printf '%s\n' "$job"
}

shoal_provision_flatcar() {
  local node="$1"
  local host="$2"
  local serial="$3"
  local transport="$4"
  local pubkey="$5"
  local files_dir="$6"
  local bmc="$7"
  local attest_policy="${8:-}"
  local net_mode="${9:-}"
  local net_addr="${10:-}"
  local net_gw="${11:-}"

  local start_json job os_blob target_disk
  start_json="$(shoal job start \
    -device "$node" \
    -system-id "$node" \
    -bmc-url "$bmc" \
    -serial-target "$serial" \
    -intent "provision flatcar ${host}" \
    -allow-disruptive \
    -allow-destructive)"
  job="$(echo "$start_json" | shoal_job_id)"
  if [[ -z "$job" || "$job" == "null" ]]; then
    echo "error: flatcar job start failed: ${start_json}" >&2
    return 1
  fi
  trap 'shoal job cancel -job "'"$job"'" -reason "os-provision cleanup" >/dev/null 2>&1 || true' RETURN

  os_blob="$(shoal blob fetch -job "$job" -source flatcar_production_image.bin.bz2 | jq -r '.blob.blob_id')"
  if [[ "$transport" == "sol" ]]; then
    if ! shoal guest boot-live -job "$job" -transport sol -timeout 5m \
      -overlay "images/flatcar.bin.bz2=${os_blob}" >/dev/null; then
      echo "error: flatcar guest boot-live failed for ${node}" >&2
      return 1
    fi
  else
    local -a boot_args=(-job "$job" -transport "$transport" -timeout 5m)
    if [[ -n "$net_mode" ]]; then
      boot_args+=(-net-mode "$net_mode")
    fi
    if [[ -n "$net_addr" ]]; then
      boot_args+=(-net-addr "$net_addr")
    fi
    if [[ -n "$net_gw" ]]; then
      boot_args+=(-net-gw "$net_gw")
    fi
    if ! shoal guest boot-live "${boot_args[@]}" >/dev/null; then
      echo "error: flatcar guest boot-live failed for ${node}" >&2
      return 1
    fi
  fi

  if [[ -n "$attest_policy" ]]; then
    shoal attest tpm -job "$job" -policy "$attest_policy" -pcr-bank sha256 | jq -e '.receipt.passed == true' >/dev/null
  fi

  target_disk="$(shoal_guest_first_disk "$job")"
  if [[ -z "$target_disk" || "$target_disk" == "null" ]]; then
    echo "error: flatcar target disk not detected" >&2
    return 1
  fi

  if [[ "$transport" == "sol" ]]; then
    shoal guest stream-image -job "$job" -src /cdrom/images/flatcar.bin.bz2 -dst "$target_disk" >/dev/null
  else
    shoal guest stream-image -job "$job" -src "blob:${os_blob}" -dst "$target_disk" >/dev/null
  fi

  shoal guest exec -job "$job" -- sh -ceu "sgdisk -e '${target_disk}' || true; partprobe '${target_disk}' 2>/dev/null || blockdev --rereadpt '${target_disk}' || true; udevadm settle 2>/dev/null || true; sleep 1; mkdir -p /mnt/oem; mount LABEL=OEM /mnt/oem" >/dev/null

  local ign
  ign="$(mktemp /tmp/shoal-flatcar-ign-XXXXXX)"
  cat >"$ign" <<EOF
{
  "ignition": { "version": "3.4.0" },
  "passwd": {
    "users": [
      {
        "name": "core",
        "sshAuthorizedKeys": ["${pubkey}"]
      }
    ]
  },
  "storage": {
    "files": [
      {
        "path": "/etc/hostname",
        "mode": 420,
        "contents": { "source": "data:,${host}%0A" }
      }
    ]
  }
}
EOF
  shoal guest put-file -job "$job" -path /mnt/oem/config.ign -file "$ign" >/dev/null
  rm -f "$ign"
  shoal guest exec -job "$job" -- sh -ceu 'mkdir -p /mnt/esp; mount PARTLABEL=EFI-SYSTEM /mnt/esp 2>/dev/null || mount LABEL=EFI-SYSTEM /mnt/esp; mkdir -p /mnt/esp/flatcar; touch /mnt/esp/flatcar/first_boot; sync; umount /mnt/esp' >/dev/null
  shoal verify inband -job "$job" \
    -check "gpt_or_mbr:${target_disk}" \
    -check "partlabel_exists:OEM" \
    -check "json_valid:/mnt/oem/config.ign" | jq -e '.assertion.passed == true' >/dev/null
  shoal guest exec -job "$job" -- sh -ceu 'sync && umount /mnt/oem && sync' >/dev/null
  shoal media eject -job "$job" >/dev/null
  shoal redfish power -job "$job" -reset ForceRestart >/dev/null
  shoal console expect -job "$job" -pattern "${host} login:" -pattern "localhost login:" -error-pattern "Kernel panic" -timeout 5m >/dev/null
  shoal verify boot-evidence -job "$job" -sol-pattern "login:" | jq -e '.assertion.passed == true' >/dev/null
  shoal verify bmc-hygiene -job "$job" | jq -e '.assertion.passed == true' >/dev/null
  shoal job complete -job "$job" -summary "flatcar ${host} provisioned" | jq -e '.state == "completed" and .receipt != null' >/dev/null
  trap - RETURN
  printf '%s\n' "$job"
}

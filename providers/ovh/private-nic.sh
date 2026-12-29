
flui_ovh_wait_for_egress() {
  flui_probe_url=https://raw.githubusercontent.com/
  flui_i=0
  while [ "$flui_i" -lt 15 ]; do
    if [ -n "$(ip -4 route show default 2>/dev/null)" ]; then
      if ! command -v curl >/dev/null 2>&1; then
        echo "[Bootstrap] Egress: default route is back (no curl to confirm)"
        return 0
      fi
      if curl -sS -m 2 -o /dev/null "$flui_probe_url" >/dev/null 2>&1; then
        echo "[Bootstrap] Egress restored after netplan apply"
        return 0
      fi
    fi
    flui_i=$((flui_i + 1))
    sleep 2
  done
  echo "[Bootstrap] WARNING: no egress 30s after netplan apply - continuing anyway"
  return 0
}

flui_ovh_configure_private_nic() {
  command -v netplan >/dev/null 2>&1 || return 0

  flui_primary=$(ip -4 route show default 2>/dev/null | awk '{print $5; exit}')
  flui_nic=''
  flui_i=0
  # Ten minutes: the interface is joined only once the system is seen running,
  # which can be four minutes after the server was asked for.
  while [ "$flui_i" -lt 300 ]; do
    for flui_path in /sys/class/net/*; do
      flui_dev=${flui_path##*/}
      [ "$flui_dev" = "lo" ] && continue
      [ "$flui_dev" = "$flui_primary" ] && continue
      [ -e "$flui_path/device" ] || continue
      ip -4 -o addr show dev "$flui_dev" 2>/dev/null | grep -q . && continue
      flui_nic=$flui_dev
      break
    done
    [ -n "$flui_nic" ] && break
    flui_i=$((flui_i + 1))
    sleep 2
  done

  if [ -z "$flui_nic" ]; then
    # Going on would bind the node to its public address. The cluster would look
    # healthy while the traffic between its nodes crosses the internet in clear.
    echo "[Bootstrap] FATAL: OVH private network interface never appeared after 600s" >&2
    return 1
  fi

  cat > /etc/netplan/60-flui-private.yaml <<FLUI_NETPLAN_EOF
network:
  version: 2
  ethernets:
    $flui_nic:
      dhcp4: true
      dhcp4-overrides:
        use-routes: false
        use-dns: false
      accept-ra: false
      optional: true
FLUI_NETPLAN_EOF
  chmod 600 /etc/netplan/60-flui-private.yaml
  netplan apply || true

  flui_i=0
  while [ "$flui_i" -lt 60 ]; do
    ip -4 -o addr show dev "$flui_nic" 2>/dev/null | grep -q . && break
    # The port can still be down when the first request for an address goes out,
    # and the pause before the next one can outlast this whole wait.
    if [ $((flui_i % 5)) -eq 4 ]; then
      networkctl reconfigure "$flui_nic" >/dev/null 2>&1 || networkctl renew "$flui_nic" >/dev/null 2>&1 || true
    fi
    flui_i=$((flui_i + 1))
    sleep 2
  done
  flui_addr=$(ip -4 -o addr show dev "$flui_nic" 2>/dev/null | awk '{print $4}')
  if [ -z "$flui_addr" ]; then
    echo "[Bootstrap] FATAL: OVH private NIC $flui_nic never received an address" >&2
    return 1
  fi
  echo "[Bootstrap] OVH private NIC $flui_nic: $flui_addr"

  flui_ovh_wait_for_egress
}
if ! flui_ovh_configure_private_nic; then
  echo "[Bootstrap] refusing to install onto a node with no private network" >&2
  exit 1
fi

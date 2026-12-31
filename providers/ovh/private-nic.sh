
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

flui_ovh_nic_of() {
  for flui_path in /sys/class/net/*; do
    [ -e "$flui_path/device" ] || continue
    [ "$(cat "$flui_path/address" 2>/dev/null)" = "$1" ] || continue
    echo "${flui_path##*/}"
    return 0
  done
}

flui_ovh_write_card_plan() {
  # Google's image registries refuse OVH's IPv6 addresses, and a server prefers
  # IPv6 when it has it. With no way out over IPv6 it uses IPv4, which works.
  cat > /etc/netplan/60-flui-private.yaml <<FLUI_NETPLAN_EOF
network:
  version: 2
  ethernets:
    flui-private:
      match:
        macaddress: "$flui_mac"
$1
      dhcp4: true
      dhcp4-overrides:
        use-routes: false
        use-dns: false
      accept-ra: false
      optional: true
      routes:
        - to: "::/0"
          type: unreachable
          metric: 1
FLUI_NETPLAN_EOF
  chmod 600 /etc/netplan/60-flui-private.yaml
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
      # Kept by hardware address: a card joined to a running server appears as
      # eth0 and gets its lasting name an instant later.
      flui_mac=$(cat "$flui_path/address" 2>/dev/null)
      [ -n "$flui_mac" ] || continue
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

  flui_ovh_write_card_plan ''
  netplan apply || true

  flui_i=0
  while [ "$flui_i" -lt 60 ]; do
    flui_nic=$(flui_ovh_nic_of "$flui_mac")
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
  # The card is named after the slot it was joined in, which is another one once
  # the server has been off. K3s is told this name, so the card has to keep it.
  flui_ovh_write_card_plan "      set-name: \"$flui_nic\""
  netplan generate || true
  echo "[Bootstrap] OVH private NIC $flui_nic: $flui_addr"

  flui_ovh_wait_for_egress
}
if ! flui_ovh_configure_private_nic; then
  echo "[Bootstrap] refusing to install onto a node with no private network" >&2
  exit 1
fi

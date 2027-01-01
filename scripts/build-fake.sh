#!/bin/sh
# Builds the simulated providers and their modules into the folder given. The
# OVHcloud, AWS, Vultr, Google Cloud, Oracle Cloud, Azure, Proxmox and OpenStack
# modules made here wait milliseconds where the real ones wait seconds.
set -eu
out=${1:?usage: build-fake.sh <folder>}
cd "$(dirname "$0")/.."
mkdir -p "$out"
CGO_ENABLED=0 go build -o "$out/" ./cmd/fakecloud ./cmd/fakeovh ./cmd/fakeopenstack ./cmd/fakeaws ./cmd/fakevultr ./cmd/fakegoogle ./cmd/fakeoracle ./cmd/fakeazure ./cmd/fakeproxmox ./cmd/fakehetzner ./cmd/flui-provider-fake ./cmd/flui-provider-hetzner
ovh=github.com/flui-cloud/infra/providers/ovh
CGO_ENABLED=0 go build -o "$out/flui-provider-ovh-hurried" -ldflags "-X $ovh.paceText=10ms -X $ovh.settleText=400ms \
  -X $ovh.bootText=200ms -X $ovh.crashText=60ms -X $ovh.calmText=10ms" ./cmd/flui-provider-ovh
aws=github.com/flui-cloud/infra/providers/aws
CGO_ENABLED=0 go build -o "$out/flui-provider-aws-hurried" -ldflags "-X $aws.paceText=10ms -X $aws.settleText=400ms -X $aws.trustText=20ms" ./cmd/flui-provider-aws
vultr=github.com/flui-cloud/infra/providers/vultr
CGO_ENABLED=0 go build -o "$out/flui-provider-vultr-hurried" -ldflags "-X $vultr.paceText=10ms -X $vultr.settleText=400ms" ./cmd/flui-provider-vultr
google=github.com/flui-cloud/infra/providers/google
CGO_ENABLED=0 go build -o "$out/flui-provider-google-hurried" -ldflags "-X $google.paceText=10ms -X $google.settleText=400ms" ./cmd/flui-provider-google
oracle=github.com/flui-cloud/infra/providers/oracle
CGO_ENABLED=0 go build -o "$out/flui-provider-oracle-hurried" -ldflags "-X $oracle.paceText=10ms -X $oracle.settleText=400ms" ./cmd/flui-provider-oracle
azure=github.com/flui-cloud/infra/providers/azure
CGO_ENABLED=0 go build -o "$out/flui-provider-azure-hurried" -ldflags "-X $azure.paceText=10ms -X $azure.settleText=400ms -X $azure.bootingText=150ms" ./cmd/flui-provider-azure
proxmox=github.com/flui-cloud/infra/providers/proxmox
CGO_ENABLED=0 go build -o "$out/flui-provider-proxmox-hurried" -ldflags "-X $proxmox.paceText=10ms -X $proxmox.settleText=400ms" ./cmd/flui-provider-proxmox
openstack=github.com/flui-cloud/infra/providers/openstack
CGO_ENABLED=0 go build -o "$out/flui-provider-openstack-hurried" -ldflags "-X $openstack.paceText=10ms -X $openstack.settleText=400ms -X $openstack.calmText=10ms" ./cmd/flui-provider-openstack

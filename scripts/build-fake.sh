#!/bin/sh
# Builds the simulated providers and their modules into the folder given. The
# OVHcloud, AWS, Vultr, Google Cloud and Oracle Cloud modules made here wait
# milliseconds where the real ones wait seconds.
set -eu
out=${1:?usage: build-fake.sh <folder>}
cd "$(dirname "$0")/.."
mkdir -p "$out"
CGO_ENABLED=0 go build -o "$out/" ./cmd/fakecloud ./cmd/fakeopenstack ./cmd/fakeaws ./cmd/fakevultr ./cmd/fakegoogle ./cmd/fakeoracle ./cmd/fakehetzner ./cmd/flui-provider-fake ./cmd/flui-provider-hetzner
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

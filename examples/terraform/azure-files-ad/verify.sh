#!/usr/bin/env bash
# Makes the domain, joins the storage account to it, and shows who may do what.
# NIMBUS_AZURE_PORT and NIMBUS_FILES_PORT are for a Nimbus on other ports.
set -euo pipefail
cd "$(dirname "$0")"
export MSYS_NO_PATHCONV=1 # Git Bash changes what looks like a path
azure=${NIMBUS_AZURE_PORT:-4701} files=${NIMBUS_FILES_PORT:-4706}
name=nimbus-example-dc account=stnimbuscorp host=stnimbuscorp.file.core.nimbus.localhost
export TF_VAR_nimbus_host=localhost:$azure
dc() { docker exec "$name" dc "$@"; }

if [ "${1:-}" = down ]; then
  terraform destroy -auto-approve -input=false # first, for it reads what the domain said
  docker rm -f "$name" >/dev/null 2>&1 || true
  rm -f domain.auto.tfvars
  exit
fi

echo "== a domain, with alice in editors, and bob"
docker build -q -t nimbus-example/dc dc >/dev/null
docker rm -f "$name" >/dev/null 2>&1 || true
docker run -d --name "$name" --hostname dc --add-host "$host:host-gateway" nimbus-example/dc >/dev/null
for _ in $(seq 60); do dc ready && break; sleep 1; done
dc ready
dc user alice 'Passw0rd!a' editors
dc user bob 'Passw0rd!b'
dc account "$account" "$host"
dc facts "$account" >domain.auto.tfvars

echo "== the storage account, which is told of the domain"
[ -d .terraform ] || terraform init -input=false >/dev/null
terraform apply -auto-approve -input=false >/dev/null

echo "== a key that the account and the domain share (kerb1)"
kerb1=$(curl -sk -X POST -H 'Content-Type: application/json' -d '{"keyName":"kerb1"}' \
  "https://localhost:$azure$(terraform output -raw account_id)/regenerateKey?api-version=2023-05-01" |
  tr '{' '\n' | sed -n '/"kerb1"/s/.*"value":"\([^"]*\)".*/\1/p')
[ -n "$kerb1" ] || { echo "Nimbus gave no kerb1" >&2; exit 1; }
dc password "$account" "$kerb1"

echo "== a directory that editors may change and bob may read"
key=$(terraform output -raw account_key)
dc mkdir "$host" "$azure" docs "$key" plans editors:0x1301bf bob:FR
dc mkdir "$host" "$azure" docs "$key" secret editors:FA

failed=0
# try USER ALLOWED|DENIED WHAT COMMANDS
try() {
  local out got=ALLOWED
  out=$(dc as "$1" "Passw0rd!${1:0:1}" "$host" "$files" docs "$4") || true
  case "$out" in *NT_STATUS_*) got=DENIED ;; esac
  printf '%-6s %-28s %s\n' "$1" "$3" "$got"
  if [ "$got" != "$2" ] || { [ "$got" = DENIED ] && [[ "$out" != *NT_STATUS_ACCESS_DENIED* ]]; }; then
    echo "  wanted $2: $out" >&2
    failed=1
  fi
}
echo "== who may do what, each with a ticket of their own"
try alice ALLOWED "writes plans/a.txt" 'put /etc/hostname plans\a.txt'
try bob ALLOWED "reads plans/a.txt" 'get plans\a.txt /dev/null'
try bob DENIED "writes plans/a.txt" 'put /etc/hostname plans\a.txt'
try bob DENIED "deletes plans/a.txt" 'rm plans\a.txt'
try alice ALLOWED "lists secret" 'ls secret\*'
try bob DENIED "lists secret" 'ls secret\*'
if [ "${1:-}" != quick ]; then
  echo "== the share's own limit comes first: Reader"
  terraform apply -auto-approve -input=false -var permission=StorageFileDataSmbShareReader >/dev/null
  try alice DENIED "writes plans/a.txt" 'put /etc/hostname plans\a.txt'
  try alice ALLOWED "reads plans/a.txt" 'get plans\a.txt /dev/null'
  terraform apply -auto-approve -input=false >/dev/null
  echo "== somebody who has left editors, with their next ticket"
  docker exec "$name" samba-tool group removemembers editors alice >/dev/null
  try alice DENIED "writes plans/a.txt" 'put /etc/hostname plans\a.txt'
  docker exec "$name" samba-tool group addmembers editors alice >/dev/null
fi
terraform plan -detailed-exitcode -input=false >/dev/null && echo "the plan is empty"
exit $failed

#!/usr/bin/env bash
# Stops the REAL Docker daemon under a running Nimbus and looks at what a user
# sees. It is for a machine that is thrown away afterwards, which is what a CI
# runner is, and refuses to run anywhere else. The unit tests of this path use
# a Fake, and could not see that Docker 29 words the failure in another way.
#
#   bin/nimbus start --clouds azure,aws &   and then   test/docker-stopped/run.sh
#
# Nimbus runs without --persist, and is stopped and started again by this.
set -euo pipefail
[ "${CI:-}" = "true" ] || { echo "this stops Docker: it only runs in CI" >&2; exit 2; }

export AWS_ACCESS_KEY_ID=nimbus AWS_SECRET_ACCESS_KEY=nimbus AWS_DEFAULT_REGION=us-east-1 AWS_PAGER=""
RG=/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-down
WEB=Microsoft.App/containerApps REGISTRY=Microsoft.ContainerRegistry/registries
arm() { # METHOD PATH [BODY]
  curl -sk -X "$1" -H 'Content-Type: application/json' "https://localhost:4701$2?api-version=2024-01-01" ${3:+-d "$3"}
}
ec2() { aws --endpoint-url http://localhost:4702 ec2 "$@" --output text; }
fail() { echo "::error::$1"; exit 1; }
settled() { # PATH, prints the state and the error once it is no longer on its way
  for _ in $(seq 1 90); do
    out=$(arm GET "$1")
    state=$(jq -r '.properties.provisioningState // empty' <<<"$out")
    case "$state" in Succeeded|Failed) echo "$state $(jq -c '.properties.error // empty' <<<"$out")"; return;; esac
    sleep 1
  done
  echo "still $state after 90 s"
}
create() { # SUFFIX
  arm PUT "$RG/providers/$REGISTRY/acr$1" '{"location":"eastus","sku":{"name":"Basic"},"properties":{}}' >/dev/null
  arm PUT "$RG/providers/$WEB/web$1" "{\"location\":\"eastus\",\"properties\":{\"managedEnvironmentId\":\"$RG/providers/Microsoft.App/managedEnvironments/env\",\"configuration\":{\"ingress\":{\"external\":true,\"targetPort\":80}},\"template\":{\"containers\":[{\"name\":\"web\",\"image\":\"nginx:alpine\"}]}}}" >/dev/null
}

stop_docker() {
  sudo systemctl stop docker.socket docker.service
  if docker version >/dev/null 2>&1; then fail "Docker still answers, so nothing below would mean anything"; fi
}
start_docker() {
  sudo systemctl start docker.socket docker.service
  for _ in $(seq 1 30); do docker version >/dev/null 2>&1 && return; sleep 1; done
  fail "Docker did not start again"
}
ours() { docker ps -a --filter label=nimbus.resource-id --format '{{.Names}} {{.Status}}'; }
none_left() { # WHEN
  for _ in $(seq 1 40); do [ -z "$(ours)" ] && return; sleep 1; done
  ours; fail "$1: containers are left"
}

echo "== Docker is stopped"
stop_docker
{ docker version 2>&1 || true; } | tail -1

echo "== what needs no container still works"
arm PUT "$RG" '{"location":"eastus"}' | jq -e '.properties.provisioningState == "Succeeded"' >/dev/null || fail "a resource group failed"
arm PUT "$RG/providers/Microsoft.Network/virtualNetworks/v" '{"location":"eastus","properties":{"addressSpace":{"addressPrefixes":["10.0.0.0/16"]}}}' | jq -e .id >/dev/null || fail "a network failed"
arm PUT "$RG/providers/Microsoft.App/managedEnvironments/env" '{"location":"eastus","properties":{}}' >/dev/null

echo "== what needs one fails soon, and says why"
began=$SECONDS
create down
for r in "$REGISTRY/acrdown" "$WEB/webdown"; do
  got=$(settled "$RG/providers/$r"); echo "$r: $got"
  case "$got" in Failed*"docker is not available"*"Start Docker"*) ;; *) fail "$r does not say that Docker is stopped";; esac
done
[ $((SECONDS - began)) -lt 30 ] || fail "it took $((SECONDS - began)) s to say so"
id=$(ec2 run-instances --image-id ami-12345678 --instance-type t3.micro --query 'Instances[0].InstanceId')
for _ in $(seq 1 30); do
  got=$(ec2 describe-instances --instance-ids "$id" --query 'Reservations[0].Instances[0].[State.Name,StateReason.Message]')
  case "$got" in pending*) sleep 1;; *) break;; esac
done
echo "EC2: $got"
case "$got" in stopped*"docker is not available"*"Start Docker"*) ;; *) fail "the instance does not say that Docker is stopped";; esac

echo "== Docker comes back, and Nimbus was not restarted"
start_docker
create up
for r in "$REGISTRY/acrup" "$WEB/webup"; do
  got=$(settled "$RG/providers/$r"); echo "$r: $got"
  case "$got" in Succeeded*) ;; *) fail "$r did not start once Docker was back";; esac
done
# The one that failed is mended by the same create, as its message says.
create down
for r in "$REGISTRY/acrdown" "$WEB/webdown"; do
  got=$(settled "$RG/providers/$r"); echo "$r again: $got"
  case "$got" in Succeeded*) ;; *) fail "$r was not mended by a second create";; esac
done
ec2 start-instances --instance-ids "$id" >/dev/null
for _ in $(seq 1 60); do
  got=$(ec2 describe-instances --instance-ids "$id" --query 'Reservations[0].Instances[0].State.Name')
  [ "$got" = running ] && break; sleep 1
done
[ "$got" = running ] || fail "the instance that could not start is $got"

echo "== deleted while Docker is stopped"
tf() { terraform -chdir=examples/terraform/aws-instance "$@" -input=false -no-color; }
tf init >/dev/null
tf apply -auto-approve | tail -3
ours
before=$(ours | wc -l)
[ "$before" -ge 6 ] || fail "only $before containers to delete"
stop_docker
ec2 terminate-instances --instance-ids "$id" >/dev/null
arm DELETE "$RG" >/dev/null
tf destroy -auto-approve | tail -1
for _ in $(seq 1 30); do [ "$(curl -sk -o /dev/null -w '%{http_code}' "https://localhost:4701$RG?api-version=2024-01-01")" = 404 ] && break; sleep 1; done
got=$(curl -sk -o /dev/null -w '%{http_code}' "https://localhost:4701$RG?api-version=2024-01-01")
[ "$got" = 404 ] || fail "the resource group still answers $got"
start_docker
none_left "Docker is back after the deletes"

echo "== Nimbus itself is stopped while Docker is"
arm PUT "$RG" '{"location":"eastus"}' >/dev/null
arm PUT "$RG/providers/Microsoft.App/managedEnvironments/env" '{"location":"eastus","properties":{}}' >/dev/null
create last
for r in "$REGISTRY/acrlast" "$WEB/weblast"; do settled "$RG/providers/$r"; done
[ "$(ours | wc -l)" -ge 2 ] || fail "nothing runs, so there is nothing to leave"
stop_docker
arm DELETE "$RG/providers/$WEB/weblast" >/dev/null
sleep 3
pkill -TERM -x nimbus
for _ in $(seq 1 60); do pgrep -x nimbus >/dev/null || break; sleep 1; done
if pgrep -x nimbus >/dev/null; then fail "Nimbus did not stop"; fi
nohup ./bin/nimbus start --clouds azure,aws >> nimbus.log 2>&1 &
for _ in $(seq 1 30); do curl -sf http://localhost:4700/api/info >/dev/null && break; sleep 1; done
start_docker
none_left "the next Nimbus"
[ ! -e "$HOME/.nimbus/docker-leftovers.json" ] || { cat "$HOME/.nimbus/docker-leftovers.json"; fail "something is still written down"; }
echo "all as it should be"

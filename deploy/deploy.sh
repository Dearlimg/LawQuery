#!/usr/bin/env bash
set -euo pipefail

image=${1:-}
if [[ ! "$image" =~ ^[a-zA-Z0-9][a-zA-Z0-9._:/-]*@sha256:[a-f0-9]{64}$ ]]; then
  echo "usage: bash deploy/deploy.sh registry/repository@sha256:digest [--render]" >&2
  exit 2
fi

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
manifests="$root/k8s"
namespace=apps

render() {
  sed "s|image: lawquery-image$|image: $image|"
}

if [[ "${2:-}" == "--render" ]]; then
  kubectl kustomize "$manifests" | render
  printf '%s\n' '---'
  render < "$manifests/migrate-job.yaml"
  exit
fi

kubectl -n "$namespace" apply -f "$manifests/configmap.yaml"
migration="$(render < "$manifests/migrate-job.yaml" | kubectl -n "$namespace" create -f - -o name)"
deadline=$((SECONDS + 210))
completed=false
while (( SECONDS < deadline )); do
  conditions="$(kubectl -n "$namespace" get "$migration" --request-timeout=5s \
    -o 'jsonpath={range .status.conditions[?(@.status=="True")]}{.type}{" "}{end}')" || conditions=""
  case " $conditions " in
    *" Failed "*) break ;;
    *" Complete "*) completed=true; break ;;
  esac
  sleep 2
done
if [[ "$completed" != true ]]; then
  echo "Migration failed or timed out: $migration" >&2
  kubectl -n "$namespace" get "$migration" -o wide || true
  kubectl -n "$namespace" logs "$migration" --all-containers=true --tail=50 || true
  exit 1
fi

kubectl -n "$namespace" apply -f "$manifests/service.yaml"
render < "$manifests/deployment.yaml" | kubectl -n "$namespace" apply -f -
kubectl -n "$namespace" rollout status deployment/lawquery --timeout=270s

#!/usr/bin/env bash
# Print the ldflags that stamp a development build with its version:
#
#   go build -ldflags "$(./scripts/dev-ldflags.sh)" -o datumctl .
#
# `go build` in a local checkout leaves the main module version as "(devel)"
# and only records the commit, so without these flags datumctl can't tell which
# tag the build is based on. Derive a Go pseudo-version from `git describe`
# (e.g. v0.25.1-0.20261219195900-e46654463b0e) the same way flake.nix does:
# it sorts after the last release and before the next one, and a dirty tree
# appends "+dev".
set -euo pipefail

rev=$(git rev-parse HEAD 2>/dev/null || true)
if [[ -z "$rev" ]]; then
  # Not a git checkout (e.g. a source tarball): leave the Go defaults alone.
  exit 0
fi

sha=${rev:0:12}
ts=$(TZ=UTC git show -s --format=%cd --date=format-local:%Y%m%d%H%M%S HEAD)
build_date=$(TZ=UTC git show -s --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ HEAD)

dirty=false
if [[ -n "$(git status --porcelain)" ]]; then
  dirty=true
fi

version=v0.0.0-${ts}-${sha}
if describe=$(git describe --tags --long 2>/dev/null) &&
  [[ "$describe" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+.*)-([0-9]+)-g[0-9a-f]+$ ]]; then
  tag=${BASH_REMATCH[1]}
  commits=${BASH_REMATCH[2]}
  if [[ "$commits" == "0" ]]; then
    version=$tag
  elif [[ "$tag" =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)(-.*)?$ ]]; then
    major=${BASH_REMATCH[1]}
    minor=${BASH_REMATCH[2]}
    patch=${BASH_REMATCH[3]}
    prerelease=${BASH_REMATCH[4]}
    if [[ -n "$prerelease" ]]; then
      version=${tag}.0.${ts}-${sha}
    else
      version=v${major}.${minor}.$((patch + 1))-0.${ts}-${sha}
    fi
  fi
fi
if [[ "$dirty" == true ]]; then
  version=${version}+dev
fi

tree_state=clean
if [[ "$dirty" == true ]]; then
  tree_state=dirty
fi

printf '%s' "-X k8s.io/component-base/version.gitVersion=${version} -X k8s.io/component-base/version.gitCommit=${rev} -X k8s.io/component-base/version.gitTreeState=${tree_state} -X k8s.io/component-base/version.buildDate=${build_date}"

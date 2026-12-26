#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
version=${1:-}
if ! printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
    echo 'usage: make release VERSION=v1.0.0' >&2
    exit 2
fi

revision=$(git rev-parse HEAD)
if ! git diff --quiet HEAD; then
    echo 'commit tracked changes before packaging' >&2
    exit 1
fi

output="$PWD/dist/release/$version"
mkdir -p "$output" "$HOME/go/pkg/mod"
stage=$(mktemp -d "$output/.build.XXXXXX")
trap 'rm -rf "$stage"' EXIT
source_name="zabbix-proxy-$version-source"
source="$stage/$source_name"
mkdir "$source"
git archive -o "$stage/source.tar" "$revision"
tar -xf "$stage/source.tar" -C "$source"

for arch in arm64 amd64; do
    name="zabbix-proxy-$version-linux-$arch"
    package="$stage/$name"
    image="zabbix-proxy-release-builder:$arch"
    mkdir -p "$package/bin"
    docker build --platform "linux/$arch" -t "$image" -f "$source/Dockerfile.dev" "$source"
    if [ "$arch" = arm64 ]; then
        docker run --rm --platform linux/arm64 \
            -u "$(id -u):$(id -g)" -e HOME=/tmp -e GOCACHE=/tmp/go-build \
            -v "$source:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" \
            "$image" go mod vendor
    fi
    docker run --rm --platform "linux/$arch" -e CGO_ENABLED=1 \
        -v "$source:/src:ro" -v "$package/bin:/out" \
        -v "$HOME/go/pkg/mod:/go/pkg/mod" -v zabbix-proxy-go-build:/root/.cache/go-build \
        "$image" go build -mod=vendor -trimpath -buildvcs=false \
        -ldflags "-s -w -X main.version=$version -X main.revision=$revision" \
        -o /out/zabbix-proxy ./cmd/zabbix-proxy
    cp -R "$source/docs" "$source/docs-site" "$source/deploy" "$source/examples" "$source/templates" "$package/"
    cp "$source/README.md" "$source/LICENSE" "$source/THIRD_PARTY.md" "$package/"
    mkdir "$package/web"
    cp "$source/web/LICENSE.yaml" "$source/web/LICENSE.react" "$source/web/package-lock.json" "$package/web/"
    COPYFILE_DISABLE=1 tar --format=ustar -czf "$stage/$name.tar.gz" -C "$stage" "$name"
done

COPYFILE_DISABLE=1 tar -czf "$stage/$source_name.tar.gz" -C "$stage" "$source_name"

cd "$stage"
set -- "zabbix-proxy-$version-linux-arm64.tar.gz" "zabbix-proxy-$version-linux-amd64.tar.gz" "$source_name.tar.gz"
shasum -a 256 "$@" > SHA256SUMS
shasum -a 256 -c SHA256SUMS
mv "$@" SHA256SUMS "$output/"

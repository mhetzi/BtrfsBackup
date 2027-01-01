#!/bin/bash

CONTAINER_ID="docker.io/library/golang:latest"
WORKDIR=${1:-"/usr/src/myapp"}

buildAll(){
    podman run --rm -it -v "./"::z -w "$WORKDIR" $CONTAINER_ID \
    bash -c '
        GOOS=linux
        ls "$WORKDIR/src/" -la
        for GOARCH in arm64 amd64; do
            export GOOS GOARCH
            GO111MODULE=on GOEXPERIMENT=jsonv2 go build -C "$WORKDIR/src/" -v -o "$WORKDIR/build/BtrfsBackup-$GOOS-$GOARCH"
        done
    '
}

buildHost() {
    podman run --rm -it -v "./":"${WORKDIR}":z -w "${WORKDIR}" $CONTAINER_ID bash -c 'GO111MODULE=on GOEXPERIMENT=jsonv2 go build -C "$WORKDIR/src/" -v -o "$WORKDIR/build/BtrfsBackup"'
}

if [[ $1 == "all" ]]; then
    buildAll
else
    buildHost
fi
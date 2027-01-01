#!/bin/bash

CONTAINER_ID="docker.io/library/golang:1.26"
WORKDIR=${2:-$(pwd)}

echo "WORKDIR: ${WORKDIR}"

buildAll(){
    podman run --rm -it -v "${WORKDIR}":/usr/src/myapp:z -w /usr/src/myapp $CONTAINER_ID \
    bash -c '
        GOOS=linux
        GO111MODULE=on
        GOEXPERIMENT=jsonv2

        ls /usr/src/myapp/src/ -la
        for GOARCH in arm64 amd64; do
            export GOOS GOARCH GO111MODULE GOEXPERIMENT
            go build -C /usr/src/myapp/src/ -v -o "/usr/src/myapp/build/btrfsBackup-$GOOS-$GOARCH"
        done
    '
}

buildHost() {
    podman run --rm -it -v "${WORKDIR}":/usr/src/myapp:z -w /usr/src/myapp $CONTAINER_ID go build -C /usr/src/myapp/src/ -v -o "/usr/src/myapp/build/btrfsBackup"
}

if [[ $1 == "all" ]]; then
    buildAll
else
    buildHost
fi
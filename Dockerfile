FROM golang:1.26-trixie AS fts
RUN apt-get update && apt-get install -y --no-install-recommends cmake ninja-build
WORKDIR /ladybug
ADD --checksum=sha256:143a1e9559d401589120dd6437b817c7e971990caa64c6270bca388412fde733 https://codeload.github.com/LadybugDB/ladybug/tar.gz/refs/tags/v0.17.0 /tmp/lbug.tar.gz
ADD --checksum=sha256:395f23e17c4b8d2bfd824618a15448cfe9722b56498cea356bfc0549385d9b8e https://codeload.github.com/ladybugdb/extensions/tar.gz/6b8d2399c0109183869599540abc8448a8c8dcf1 /tmp/ext.tar.gz
RUN tar xf /tmp/lbug.tar.gz --strip-components=1 && tar xf /tmp/ext.tar.gz -C extension --strip-components=1
RUN cmake -S . -B build -G Ninja -DBUILD_EXTENSIONS=fts -DCMAKE_BUILD_TYPE=Release && cmake --build build --target lbug_fts_extension -j4

FROM node:22-trixie-slim AS frontend
WORKDIR /web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26-trixie AS build
WORKDIR /src
COPY scripts/ scripts/
RUN python3 scripts/setup-native.py
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/*.go web/
COPY --from=frontend /web/dist web/dist
RUN sh scripts/go.sh build -o /cmdb ./cmd/cmdb

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl libgomp1 libstdc++6 && rm -rf /var/lib/apt/lists/* && useradd --uid 10001 --create-home cmdb && install -d -o cmdb -g cmdb -m 0700 /data /config /backups
COPY --from=build /src/.cache/native/liblbug.so /usr/local/lib/liblbug.so.0
RUN ldconfig
COPY --from=build /cmdb /usr/local/bin/
ARG TARGETARCH
COPY --from=fts /ladybug/extension/fts/build/libfts.lbug_extension /home/cmdb/.lbdb/extension/0.17.0/linux_${TARGETARCH}/fts/
RUN mkdir -p /home/cmdb/.lbdb/extension/0.17.0/linux_${TARGETARCH}/common
USER cmdb
ENV HOME=/home/cmdb CMDB_DATABASE=/data/main.lbdb
EXPOSE 8765
ENTRYPOINT ["cmdb"]
CMD ["serve","--host","0.0.0.0","--port","8765","--auth-dir","/config"]

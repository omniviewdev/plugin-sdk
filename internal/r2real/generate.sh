#!/bin/sh
# buf generate with local generators, as the remote ones need the network. GOBIN needs protoc-gen-go v1.36.11 and protoc-gen-go-grpc v1.3.0.
buf generate --path proto/resource/v2 --template '{"version":"v1","plugins":[{"plugin":"go","out":".","opt":["paths=source_relative"]},{"plugin":"go-grpc","out":".","opt":["paths=source_relative","require_unimplemented_servers=false"]}]}'

#!/usr/bin/env bash
# Generates the .NET server SDK client from the OpenAPI 3.0 document with NSwag, in a .NET SDK container, so no
# local .NET install is needed.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
image="mcr.microsoft.com/dotnet/sdk:10.0@sha256:90e7fd8e883c907d946b623372587fbca8c4f89e10823881f38409610c907fde"
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e DOTNET_CLI_TELEMETRY_OPTOUT=1 -e DOTNET_NOLOGO=1 \
  -v "$PWD:/repo" -w /repo/sdk/dotnet "$image" sh -c '
    dotnet tool restore >/dev/null 2>&1 &&
    dotnet nswag openapi2csclient /input:../../api/openapi-3.0.json /output:src/Generated.cs \
      /namespace:Parley.Server.Sdk /className:ParleyApi /jsonLibrary:SystemTextJson /jsonLibraryVersion:9.0 /generateClientInterfaces:false \
      /useBaseUrl:false /injectHttpClient:true /disposeHttpClient:false /generateOptionalPropertiesAsNullable:true \
      /generateNullableReferenceTypes:true /operationGenerationMode:SingleClientFromOperationId >/dev/null'

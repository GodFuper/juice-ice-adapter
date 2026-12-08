$ErrorActionPreference = "Stop"

cmake --build --preset windows-x64-release
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

ctest --test-dir build/windows-x64-release -C Release --output-on-failure
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

python scripts/check-docs.py --compile-examples
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

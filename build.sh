#!/bin/sh
set -e
here=$(cd "$(dirname "$0")" && pwd); bin=$1; out=$2
if [ ! -s "$here/engine/engine.zip" ]; then
st=$(mktemp -d); mkdir -p "$here/engine"
cp "$bin"/*.dll "$bin/llama-server.exe" "$st/"
for c in sapphirerapids cooperlake cascadelake cannonlake ivybridge piledriver; do rm "$st/ggml-cpu-$c.dll"; done
gcc=/usr/lib/gcc/x86_64-w64-mingw32/13-posix
cp $gcc/libstdc++-6.dll $gcc/libgcc_s_seh-1.dll /usr/x86_64-w64-mingw32/lib/libwinpthread-1.dll "$st/"
x86_64-w64-mingw32-strip "$st"/*.dll "$st"/*.exe
cp "$here/engine/LICENSES.txt" "$st/"
rm -f "$here/engine/engine.zip"; touch -d 2026-01-01T00:00:00Z "$st"/*
(cd "$st" && zip -q -9 -X "$here/engine/engine.zip" *)
rm -r "$st"
fi
cd "$here"
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H windowsgui -s -w" -o "$out" .
ls -la "$out"

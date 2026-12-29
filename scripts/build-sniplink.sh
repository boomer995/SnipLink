#!/usr/bin/env bash
# Build the two SnipLink portable editions on Apple Silicon. The unmodified
# upstream package steps can still run independently, without Go.
set -euo pipefail

if [[ $# != 2 || $1 != /* || $2 != /* || $1 == / || $2 == / ]]; then
    echo "Usage: $0 /absolute/scratch-directory /absolute/zip-directory" >&2
    exit 2
fi
scratch=$1
out=$2
cd "$(dirname "$0")/.."
[[ "$(uname -s)-$(uname -m)" == Darwin-arm64 ]] || { echo "Build on an Apple Silicon Mac." >&2; exit 1; }
[[ "$(zig version)" == 0.17.1 ]] || { echo "Zig 0.17.1 required." >&2; exit 1; }
[[ -f 快速开始.md && -f LICENSE ]] || { echo "Missing guide or license." >&2; exit 1; }
goroot=$(cd link && go env GOROOT)
mkdir -p "$scratch/mac" "$scratch/win/ocr-2" "$out"
stage=$(mktemp -d "$scratch/stage.XXXXXXXX")
trap 'rm -r "$stage"' EXIT

# The upstream Windows packager invokes curl.exe when the archive is absent.
# Supply its pinned archive on macOS before the cross-build.
model="$scratch/win/ocr-2/sniplite_ocr.zip"
digest=95f755e54b201f0276e6e024300ff9185486774301cdfdeae57dc874caffb29e
check_model() {
    [[ "$(shasum -a 256 "$1" | awk '{print $1}')" == "$digest" ]]
}
if [[ ! -f "$model" ]]; then
    for repo in sniplite-ocr sniplite; do
        if curl --disable --proto '=https' --retry 3 --max-time 180 --max-filesize 12000000 -fsSL \
            "https://github.com/MrTangLuyao/$repo/releases/download/ocr-2/sniplite_ocr.zip" \
            -o "$stage/ocr.zip" && check_model "$stage/ocr.zip"; then
            mv "$stage/ocr.zip" "$model"
            break
        fi
    done
fi
[[ -f "$model" ]] && check_model "$model" || { echo "Missing or invalid Windows OCR archive." >&2; exit 1; }

SIGN_ID=- zig build package -Dedition=portable_full -p "$scratch/mac"
zig build package -Dedition=portable_full -Dtarget=x86_64-windows-gnu -Dcpu=baseline -p "$scratch/win"

mac="$stage/mac"
win="$stage/win/SnipLink"
app="$mac/SnipLink.app"
mkdir -p "$mac" "$win"
ditto --norsrc --noextattr "$scratch/mac/sniplite.app" "$app"
codesign -d --entitlements - --xml "$app" > "$stage/audio.plist" 2>/dev/null
# A portable_full executable has an appended OCR ZIP. The worker resolves
# GetModuleFileNameW at runtime, so the executable may be renamed intact.
portable=("$scratch/win/packages"/sniplite_*_portable_full.exe)
if [[ ${#portable[@]} != 1 || ! -f "${portable[0]}" ]]; then
    echo "Expected one portable_full executable in $scratch/win/packages." >&2
    exit 1
fi
cp "${portable[0]}" "$win/SnipLink.exe"
(
    cd link
    MACOSX_DEPLOYMENT_TARGET=14.0 CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 \
        go build -trimpath -ldflags='-s -w' -o "$app/Contents/MacOS/sniplink-sync" .
    GOOS=windows GOARCH=amd64 CGO_ENABLED=0 \
        go build -trimpath -ldflags='-s -w -H=windowsgui' -o "$win/sniplink-sync.exe" .
)

# Ship all notices beside each guide and inside the standalone app bundle.
for dir in "$mac" "$win" "$app/Contents/Resources"; do
    cp LICENSE 快速开始.md "$dir/"
    cp "$goroot/LICENSE" "$dir/LICENSE-Go.txt"
    archive="$scratch/mac/ocr-2/sniplite_ocr_macos_arm64.zip"
    if [[ "$dir" == "$win" ]]; then archive=$model; fi
    unzip -q -j "$archive" 'ocr/*.txt' -d "$dir/OCR-Licenses"
done

info="$app/Contents/Info.plist"
plutil -replace CFBundleName -string SnipLink "$info"
plutil -replace CFBundleDisplayName -string SnipLink "$info"
plutil -replace CFBundleIdentifier -string local.sniplink.desktop "$info"
plutil -replace NSLocalNetworkUsageDescription -string \
    "Share clipboard text, images and files with a paired device, or send selected images to your configured Umi-OCR service." "$info"
printf '%s\n' '"NSLocalNetworkUsageDescription" = "与已配对的设备共享剪贴板文字、图片和文件，或将选区图片发送到你配置的 Umi-OCR 服务。";' \
    >> "$app/Contents/Resources/zh-Hans.lproj/InfoPlist.strings"
printf '%s\n' '"NSLocalNetworkUsageDescription" = "與已配對的裝置共享剪貼簿文字、圖片和檔案，或將選取的圖片傳送至你設定的 Umi-OCR 服務。";' \
    >> "$app/Contents/Resources/zh-Hant.lproj/InfoPlist.strings"

# Preserve the recorder's microphone entitlement. Sign the nested executable
# first so the final bundle seal covers the exact helper being distributed.
# A rebuild at a new Git revision changes Go's build metadata and the ad-hoc
# signature. A UI-only release may retain the previous signed helper, preserving
# its login Keychain identity. Require matching sources and the released hash.
if [[ -n "${SNIPLINK_MAC_SYNC_210:-}" ]]; then
    [[ "$(git rev-parse 'v2.1.0^{commit}')" == 8cc261d08248c76df6ad5342489fba61c259872a ]]
    git diff --quiet v2.1.0 -- link
    [[ -z "$(git ls-files --others --exclude-standard -- link)" ]]
    [[ "$(shasum -a 256 "$SNIPLINK_MAC_SYNC_210" | awk '{print $1}')" == 8d6e914600e3572b1de7cfe56849c1e2bb03d04994079a500f30028ec5ad035e ]]
    codesign --verify --strict "$SNIPLINK_MAC_SYNC_210"
    cp "$SNIPLINK_MAC_SYNC_210" "$app/Contents/MacOS/sniplink-sync"
else
    codesign --force --options runtime --sign - --identifier local.sniplink.desktop.sync "$app/Contents/MacOS/sniplink-sync"
fi
codesign --force --options runtime --sign - --identifier local.sniplink.desktop --entitlements "$stage/audio.plist" "$app"
codesign --verify --strict --deep "$app"
codesign -d --entitlements - --xml "$app" 2>/dev/null | grep -Fq '<key>com.apple.security.device.audio-input</key>'

# Set the ZIP UTF-8 flag for non-ASCII filenames (including the guide) and
# preserve executable bits. No AppleDouble metadata or build timestamps.
python3 - "$stage" <<'PY'
from pathlib import Path
import sys
import zipfile

stage = Path(sys.argv[1])
with zipfile.ZipFile(stage / "win/SnipLink/SnipLink.exe") as packed:
    if "sniplite.exe" not in packed.namelist() or packed.testzip() is not None:
        raise SystemExit("Invalid portable OCR package")
for platform, name in [("mac", "macOS-arm64"), ("win", "Windows-x64")]:
    root = stage / platform
    dest = stage / ("SnipLink-" + name + ".zip")
    with zipfile.ZipFile(dest, "w") as archive:
        for path in sorted(root.rglob("*")):
            if not path.is_file() or path.name == ".DS_Store":
                continue
            entry = zipfile.ZipInfo(path.relative_to(root).as_posix())
            entry.external_attr = path.stat().st_mode << 16
            archive.writestr(entry, path.read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
    with zipfile.ZipFile(dest) as archive:
        if archive.testzip() is not None:
            raise SystemExit("Corrupt ZIP: " + str(dest))
PY

ditto -x -k "$stage/SnipLink-macOS-arm64.zip" "$stage/check"
codesign --verify --strict --deep "$stage/check/SnipLink.app"
if [[ -e "$scratch/mac/SnipLink.app" ]]; then
    mv "$scratch/mac/SnipLink.app" "$stage/previous.app"
fi
mv "$app" "$scratch/mac/SnipLink.app"
mv "$stage/SnipLink-macOS-arm64.zip" "$stage/SnipLink-Windows-x64.zip" "$out/"
printf 'Built %s\n' "$out/SnipLink-macOS-arm64.zip" "$out/SnipLink-Windows-x64.zip" "$scratch/mac/SnipLink.app"

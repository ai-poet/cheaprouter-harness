#!/bin/sh
set -eu

root=$(CDPATH= cd -- "${SAILRY_HARNESS_ROOT:?SAILRY_HARNESS_ROOT is required}" && pwd -P)
native=${SAILRY_NATIVE_DIR:?SAILRY_NATIVE_DIR is required}
builder="$root/cmd/sailry-mobile/build.sh"
if [ ! -f "$builder" ]; then
    printf 'Sailry native builder is missing: %s\n' "$builder" >&2
    exit 1
fi
checkout=$(git --no-pager -C "$root" rev-parse --show-toplevel)
if [ "$root" != "$(CDPATH= cd -- "$checkout" && pwd -P)" ]; then
    printf 'Sailry Harness root is not a checkout root: %s\n' "$root" >&2
    exit 1
fi
revision=$(git --no-pager -C "$root" rev-parse --verify HEAD)
if [ "$revision" != "${SAILRY_HARNESS_REVISION:-$revision}" ]; then
    printf 'Harness revision mismatch in %s: expected %s, found %s\n' \
        "$root" "$SAILRY_HARNESS_REVISION" "$revision" >&2
    exit 1
fi
printf 'Building Sailry native from %s (%s) into %s\n' "$root" "$revision" "$native"

platform=${1:?A platform is required}
target=${2:?A target is required}
shift 2
case "$platform" in
    android)
        sh "$builder" android "$target"
        for library in libsailry_mobile.so libsailry_iroh.so; do
            source="$root/.runtime/native/android-mobile-jni/$target/$library"
            product="$native/$target/$library"
            if [ ! "$source" -ef "$product" ]; then
                mkdir -p "$native/$target"
                cp "$source" "$product"
            fi
        done
        ;;
    ios)
        [ "$#" -gt 0 ] || { printf '%s\n' 'An iOS architecture is required' >&2; exit 1; }
        architectures=$*
        for architecture in $architectures; do
            sh "$builder" ios "$target" "$architecture"
        done
        # Xcode links target-wide products, with all requested simulator slices.
        for artifact in libsailry_mobile.a SailryIroh.framework/SailryIroh; do
            set --
            for architecture in $architectures; do
                case "$target/$architecture" in
                    iphoneos/arm64) slice=ios-arm64 ;;
                    iphonesimulator/arm64) slice=ios-simulator-arm64 ;;
                    iphonesimulator/x86_64) slice=ios-simulator-amd64 ;;
                    *) printf '%s\n' 'Unsupported iOS slice' >&2; exit 1 ;;
                esac
                set -- "$@" "$root/.runtime/native/$slice/$artifact"
            done
            mkdir -p "$(dirname -- "$native/$artifact")"
            if [ "$#" -eq 1 ]; then
                cp "$1" "$native/$artifact"
            else
                xcrun lipo -create "$@" -output "$native/$artifact"
            fi
        done
        cp "$(dirname -- "$1")/Info.plist" "$native/SailryIroh.framework/Info.plist"
        ;;
    *) printf '%s\n' 'Unsupported Sailry Mobile platform' >&2; exit 1 ;;
esac

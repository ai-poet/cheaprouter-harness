#!/bin/sh
set -eu

tool=$(dirname -- "$0")/../tool/build_native.sh
native=${SAILRY_NATIVE_DIR:?SAILRY_NATIVE_DIR is required}
set -f
sh "$tool" ios "${PLATFORM_NAME:?PLATFORM_NAME is required}" ${ARCHS:?ARCHS is required}
destination="${TARGET_BUILD_DIR:?TARGET_BUILD_DIR is required}/${FRAMEWORKS_FOLDER_PATH:?FRAMEWORKS_FOLDER_PATH is required}/SailryIroh.framework"
mkdir -p "$destination"
cp "$native/SailryIroh.framework/Info.plist" "$destination/Info.plist"
cp "$native/SailryIroh.framework/SailryIroh" "$destination/SailryIroh"
if [ "${CODE_SIGNING_ALLOWED:-YES}" != NO ] && [ -n "${EXPANDED_CODE_SIGN_IDENTITY:-}" ]; then
    codesign --force --sign "$EXPANDED_CODE_SIGN_IDENTITY" "$destination"
fi

# Mobile Remote Controller (`apps/mobile`)

CheapRouter Harness includes a peer-to-peer Flutter mobile remote controller
backed by the Go Client and Link runtime via a C ABI (`cmd/sailry-mobile` ->
`apps/mobile/packages/sailry_bridge`).

The mobile app has **no account or cloud login** (no CheapRouter login, no
Sailry cloud login, no subscription/billing UI, and no cloud update check).
It connects directly to paired Hosts via iroh pairing tickets, 6-digit pairing
codes, or desktop pairing QR codes to browse sessions, send messages, inspect
execution timelines, handle approvals/questions, participate in group chats,
search cached transcripts offline (via Drift SQLite), and forward remote ports.
Interactive mobile terminal (`xterm2_core`) and mobile Files/Git views were
retired upstream and are not part of `apps/mobile` (Desktop terminal remains
unaffected).

## Identifiers

- **Display name**: `CheapRouter Harness`
- **Android `applicationId` / `namespace`**: `cc.cheaprouter.harness`
- **iOS `PRODUCT_BUNDLE_IDENTIFIER`**: `cc.cheaprouter.harness`
- **iOS `DEVELOPMENT_TEAM`**: placeholder constant `CHEAPROUTER_APPLE_TEAM_ID`
  in `apps/mobile/ios/Flutter/Sailry.xcconfig` (replace with CheapRouter's Apple
  Developer Team ID before signing a device or App Store release)
- **Version**: `0.3.0+32` (`apps/mobile/pubspec.yaml`; Android `versionCode` >= 32)
- **Icon source**: `assets/branding/cheaprouter.png` (1024x1024 RGBA)

## Prerequisites

- **Go**: `1.27.3` (`unset GOROOT && export GOTOOLCHAIN=go1.27.3`)
- **Flutter**: version pinned in `apps/mobile/.flutter-version` (`3.44.7`)
- **Rust**: `rustup` with toolchain `1.98.0` and the target of each slice
  (`aarch64-linux-android`, `aarch64-apple-ios`, ...) for `native/iroh`
- **Android**: JDK 17, Android SDK `platforms;android-36`,
  `build-tools;36.0.0`, Android NDK `28.2.13676358`
- **iOS**: macOS with Xcode, CocoaPods, and an Apple Developer Team /
  provisioning profile for `cc.cheaprouter.harness` (for physical devices)

## Android Builds

Gradle (`apps/mobile/android/app/build.gradle.kts`) automatically invokes
`apps/mobile/tool/build_native.sh` -> `cmd/sailry-mobile/build.sh android <abi>`
during `preBuild` to compile `libsailry_mobile.so` (Go + Dart Native Port DL
API in `cmd/sailry-mobile/dart/`) and `libsailry_iroh.so` (Rust) into
`.runtime/native/android-mobile-jni/<abi>/`. Both ship in the APK: Link has no
transport without iroh. `MainActivity` extends `PairingScannerActivity` and
calls `ai.sailry.bridge.Native.initialize(applicationContext)` to load them and
hand iroh the application context, and the Dart bridge's `initialize` loads
iroh into the Go runtime before a controller opens. The package name
`ai.sailry.bridge` is fixed by the JNI symbol exported from `native/iroh`.
When `--target-platform android-arm64` is passed, Gradle's `ndk.abiFilters`
restricts packaged native libraries (including `drift_flutter` /
`sqlite3_flutter_libs` and `rustls-platform-verifier`) to `arm64-v8a` only.

### Debug APK (arm64-v8a)

```sh
cd apps/mobile
flutter pub get
flutter build apk --debug --target-platform android-arm64
```

Output: `apps/mobile/build/app/outputs/flutter-apk/app-debug.apk`.

### Release APK (arm64-v8a)

Local unsigned/debug-signed release build:

```sh
cd apps/mobile
flutter pub get
flutter build apk --release --target-platform android-arm64
```

Distribution-signed release build (all four keystore variables are required
together; set `SAILRY_ANDROID_RELEASE=1` to enforce signing):

```sh
export SAILRY_ANDROID_RELEASE=1
export ANDROID_KEYSTORE_PATH=/path/to/release.jks
export ANDROID_STORE_PASSWORD=...
export ANDROID_KEY_ALIAS=...
export ANDROID_KEY_PASSWORD=...

cd apps/mobile
flutter pub get
flutter build apk --release --target-platform android-arm64
```

Output: `apps/mobile/build/app/outputs/flutter-apk/app-release.apk`.

### Building the native libraries standalone

```sh
export ANDROID_NDK_HOME="$ANDROID_HOME/ndk/28.2.13676358"
sh cmd/sailry-mobile/build.sh android arm64-v8a
```

Supported ABIs: `arm64-v8a`, `armeabi-v7a`, `x86_64`.

## iOS Builds (macOS Only)

iOS builds require macOS with Xcode and CocoaPods. The Xcode project
(`apps/mobile/ios/Runner.xcodeproj`) has a build phase (`Build Sailry Native`)
that runs `apps/mobile/ios/build_native.sh` -> `apps/mobile/tool/build_native.sh`
-> `cmd/sailry-mobile/build.sh ios` to build and `lipo` `libsailry_mobile.a`
and `SailryIroh.framework` into `$(BUILT_PRODUCTS_DIR)/SailryNative`, then
embeds and signs the framework in the app.

### Simulator Build

```sh
cd apps/mobile
flutter pub get
flutter build ios --simulator --debug
```

### Device / Archive Build

1. Replace `CHEAPROUTER_APPLE_TEAM_ID` in `apps/mobile/ios/Flutter/Sailry.xcconfig`
   with CheapRouter's Apple Developer Team ID (or pass it via `xcodebuild`).
2. Open `apps/mobile/ios/Runner.xcworkspace` in Xcode.
3. Select the `Runner` target -> **Signing & Capabilities**.
4. Verify Bundle Identifier `cc.cheaprouter.harness`, the CheapRouter Apple
   Developer Team, and the provisioning profile.
5. Build from Xcode or via Flutter:

```sh
cd apps/mobile
flutter pub get
flutter build ipa --release
```

## Verification

Go core & mobile bridge:

```sh
unset GOROOT
export GOTOOLCHAIN=go1.27.3 CGO_ENABLED=0
go build ./...
go vet ./...
go test ./internal/client/... ./internal/mobile/...

# Host CGO shared library sanity check
CGO_ENABLED=1 go build -buildmode=c-shared -o /tmp/libsailry_mobile.so ./cmd/sailry-mobile
```

Flutter analysis & widget/unit tests:

```sh
cd apps/mobile
flutter pub get
flutter analyze
flutter test
```

## CI

Manual Android debug builds are available via GitHub Actions workflow
`.github/workflows/mobile-android-debug.yml` (`workflow_dispatch` only; does
not block desktop test or release pipelines).

`.github/workflows/mobile-android-release.yml` builds the signed APK and AAB.
A `v*` tag attaches them to that tag's release. To replace the Android build
on a published release without a new tag (which would also start the desktop
release), run it manually from `main` with `release_tag` set to that release,
for example `v0.5.1`. The Mobile version in `apps/mobile/pubspec.yaml` is
independent of the desktop version; raise its build number so the new APK
installs over the old one.

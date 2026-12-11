import groovy.json.JsonSlurper

plugins {
    id("com.android.application")
    // The Flutter Gradle Plugin must be applied after the Android and Kotlin Gradle plugins.
    id("dev.flutter.flutter-gradle-plugin")
}

val releaseSigning = listOf(
    "ANDROID_KEYSTORE_PATH", "ANDROID_STORE_PASSWORD", "ANDROID_KEY_ALIAS", "ANDROID_KEY_PASSWORD"
).associateWith { System.getenv(it) }
val hasReleaseSigning = releaseSigning.values.all { !it.isNullOrBlank() }
require(releaseSigning.values.all { it.isNullOrBlank() } || hasReleaseSigning) {
    "Android release signing configuration is incomplete"
}
require(System.getenv("SAILRY_ANDROID_RELEASE") != "1" || hasReleaseSigning) {
    "Android distribution requires release signing credentials"
}

val harnessRoot = rootProject.file(providers.environmentVariable("SAILRY_HARNESS_ROOT").orElse("../../..").get())
val checkedOutRevision = providers.exec {
    workingDir(harnessRoot)
    commandLine("git", "--no-pager", "rev-parse", "--verify", "HEAD")
}.standardOutput.asText.map { it.trim() }
val harnessRevision = providers.environmentVariable("SAILRY_HARNESS_REVISION").orElse(checkedOutRevision)
val sailryJniDir = rootProject.file(providers.environmentVariable("SAILRY_NATIVE_DIR")
    .orElse(File(harnessRoot, ".runtime/native/android-mobile-jni").path).get())
val nativeBuilder = rootProject.file("../tool/build_native.sh")

android {
    namespace = "cc.cheaprouter.harness"
    compileSdk = flutter.compileSdkVersion
    ndkVersion = flutter.ndkVersion

    sourceSets.getByName("main").jniLibs.srcDir(sailryJniDir)
    sourceSets.getByName("main").java.srcDir(File(harnessRoot, "apps/mobile/platform/android"))

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
        // flutter_local_notifications requires library desugaring.
        isCoreLibraryDesugaringEnabled = true
    }

    defaultConfig {
        applicationId = "cc.cheaprouter.harness"
        minSdk = flutter.minSdkVersion
        targetSdk = flutter.targetSdkVersion
        versionCode = flutter.versionCode
        versionName = flutter.versionName
        proguardFiles("consumer-rules.pro")
        // Flutter's default filters also admit other ABIs from dependency AARs.
        if (providers.gradleProperty("target-platform").orNull == "android-arm64") {
            ndk {
                abiFilters.clear()
                abiFilters.add("arm64-v8a")
            }
        }
    }

    signingConfigs {
        if (hasReleaseSigning) {
            create("distribution") {
                storeFile = file(releaseSigning.getValue("ANDROID_KEYSTORE_PATH")!!)
                storePassword = releaseSigning.getValue("ANDROID_STORE_PASSWORD")
                keyAlias = releaseSigning.getValue("ANDROID_KEY_ALIAS")
                keyPassword = releaseSigning.getValue("ANDROID_KEY_PASSWORD")
            }
        }
    }

    buildTypes {
        release {
            // Local and CI builds keep their disposable signer; tag builds require distribution credentials.
            signingConfig = signingConfigs.getByName(if (hasReleaseSigning) "distribution" else "debug")
        }
    }
}

// The iroh library verifies relay TLS through the platform verifier; its
// companion Android library ships inside the locked Rust crate.
val rustMetadata = providers.exec {
    workingDir(harnessRoot)
    commandLine("rustup", "run", "1.98.0", "cargo", "metadata", "--locked", "--format-version", "1",
        "--manifest-path", "native/iroh/Cargo.toml",
        "--filter-platform", "aarch64-linux-android")
}.standardOutput.asText
val packages = (JsonSlurper().parseText(rustMetadata.get()) as Map<*, *>)["packages"] as List<*>
val verifier = packages.map { it as Map<*, *> }.first { it["name"] == "rustls-platform-verifier-android" }
repositories {
    maven {
        url = uri(File(File(verifier["manifest_path"] as String).parentFile, "maven"))
    }
}
dependencies {
    implementation("com.journeyapps:zxing-android-embedded:4.3.0")
    coreLibraryDesugaring("com.android.tools:desugar_jdk_libs:2.1.4")
    implementation("rustls:rustls-platform-verifier:${verifier["version"]}")
}

val nativePlatforms = providers.gradleProperty("target-platform").orNull
    ?.split(",") ?: listOf("android-arm", "android-arm64", "android-x64")
val nativeAbis = nativePlatforms.map {
    when (it) {
        "android-arm" -> "armeabi-v7a"
        "android-arm64" -> "arm64-v8a"
        "android-x64" -> "x86_64"
        else -> error("Unsupported Sailry Mobile target: $it")
    }
}
val prepareSailryNative = tasks.register("prepareSailryNative") {
    inputs.files(nativeBuilder, fileTree(File(harnessRoot, "internal")),
        fileTree(File(harnessRoot, "assets/catalogs")), fileTree(File(harnessRoot, "cmd/sailry-mobile")),
        fileTree(File(harnessRoot, "native/iroh/src")),
        File(harnessRoot, "go.mod"), File(harnessRoot, "go.sum"),
        File(harnessRoot, "native/iroh/Cargo.toml"), File(harnessRoot, "native/iroh/Cargo.lock"))
    inputs.property("harnessRoot", harnessRoot.absolutePath)
    inputs.property("harnessRevision", harnessRevision)
    inputs.property("checkedOutRevision", checkedOutRevision)
    inputs.property("abis", nativeAbis.joinToString(","))
    inputs.property("ndkVersion", flutter.ndkVersion)
    outputs.files(nativeAbis.flatMap { abi ->
        listOf(File(sailryJniDir, "$abi/libsailry_mobile.so"), File(sailryJniDir, "$abi/libsailry_iroh.so"))
    })
    doLast {
        nativeAbis.forEach { abi ->
            providers.exec {
                environment("ANDROID_NDK_HOME", androidComponents.sdkComponents.ndkDirectory.get().asFile.absolutePath)
                environment("SAILRY_ANDROID_API", android.defaultConfig.minSdk.toString())
                environment("SAILRY_HARNESS_ROOT", harnessRoot.absolutePath)
                environment("SAILRY_HARNESS_REVISION", harnessRevision.get())
                environment("SAILRY_NATIVE_DIR", sailryJniDir.absolutePath)
                commandLine("sh", nativeBuilder.absolutePath, "android", abi)
            }.result.get().assertNormalExitValue()
        }
    }
}
tasks.named("preBuild").configure { dependsOn(prepareSailryNative) }

kotlin {
    compilerOptions {
        jvmTarget = org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17
    }
}

flutter {
    source = "../.."
}

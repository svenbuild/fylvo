plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.compose")
    id("org.jetbrains.kotlin.plugin.serialization")
}

android {
    namespace = "io.github.svenbuild.fylvo.android"
    compileSdk = 36

    defaultConfig {
        applicationId = "io.github.svenbuild.fylvo.android"
        minSdk = 28
        targetSdk = 36
        versionCode = 24
        versionName = "1.8.4"
    }

    // Fylvo ships English and German only; keep libraries from adding other languages.
    androidResources {
        localeFilters += listOf("en", "de")
    }
    // The language can be switched in the app, so an app bundle must keep all languages in the base APK.
    bundle {
        language {
            enableSplit = false
        }
    }

    // Fylvo release key. It stays outside the repo: the keystore path comes from the Gradle
    // property fylvoKeystore (in ~/.gradle/gradle.properties), the password from the environment
    // variable FYLVO_KEYSTORE_PASSWORD at build time. Without both, release builds stay unsigned.
    val keystorePath = providers.gradleProperty("fylvoKeystore").orNull
    val keystorePassword = System.getenv("FYLVO_KEYSTORE_PASSWORD")
    val canSign = keystorePath != null && !keystorePassword.isNullOrEmpty()
    if (canSign) {
        signingConfigs {
            create("fylvo") {
                storeFile = file(keystorePath!!)
                storePassword = keystorePassword
                keyAlias = "fylvo"
                keyPassword = keystorePassword
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
            // Never the debug key: signed with the Fylvo key or not at all.
            if (canSign) signingConfig = signingConfigs.getByName("fylvo")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlin {
        compilerOptions {
            jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
        }
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    testOptions {
        unitTests.isIncludeAndroidResources = true
    }

    packaging {
        resources {
            excludes += "/META-INF/{AL2.0,LGPL2.1}"
        }
    }
}

// The Android versions the tests play: 9, 10, 14 and 15, as this version of Robolectric names them (its
// DefaultSdkProvider; it needs the newest one for all tests). Gradle loads them before the tests and keeps them;
// Robolectric would load them in the middle of a test, which then fails.
val robolectricFolder by tasks.registering(Sync::class) {
    listOf("9-robolectric-4913185-2", "10-robolectric-5803371", "14-robolectric-10818077", "15-robolectric-12650502").forEach {
        // Each on its own: together only the newest would be loaded.
        val android = dependencies.create("org.robolectric:android-all-instrumented:$it-i7")
        from(configurations.detachedConfiguration(android).apply { isTransitive = false })
    }
    into(layout.buildDirectory.dir("robolectric"))
}
tasks.withType<Test>().configureEach {
    dependsOn(robolectricFolder)
    systemProperty("robolectric.offline", "true")
    systemProperty("robolectric.dependency.dir", layout.buildDirectory.dir("robolectric").get().asFile.path)
}

dependencies {
    val composeBom = platform("androidx.compose:compose-bom:2024.12.01")
    implementation(composeBom)

    implementation("androidx.core:core-ktx:1.15.0")
    // Per-app language (AppCompatDelegate.setApplicationLocales), see util/AppLanguage.kt.
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("androidx.activity:activity-compose:1.9.3")
    implementation("androidx.lifecycle:lifecycle-viewmodel-compose:2.8.7")
    implementation("androidx.lifecycle:lifecycle-runtime-compose:2.8.7")
    implementation("androidx.datastore:datastore-preferences:1.1.1")
    implementation("androidx.documentfile:documentfile:1.0.1")
    // Fylvo: the app lock (data/AppLock.kt).
    implementation("androidx.biometric:biometric:1.1.0")
    implementation("androidx.work:work-runtime-ktx:2.10.0")
    // Installs the shipped baseline profile on sideloaded installs; 1.3 refuses Android 15 and newer.
    implementation("androidx.profileinstaller:profileinstaller:1.4.1")

    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.material:material-icons-extended")

    implementation("com.squareup.retrofit2:retrofit:2.11.0")
    implementation("com.squareup.okhttp3:okhttp:4.12.0")
    implementation("com.jakewharton.retrofit:retrofit2-kotlinx-serialization-converter:1.0.0")
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.7.3")

    // Fylvo: Markdown preview in the text editor (Apache 2.0; no image module, so no remote images).
    implementation("com.mikepenz:multiplatform-markdown-renderer-m3:0.28.0")
    // Fylvo: storage sign-ins in a Custom Tab (never a WebView).
    implementation("androidx.browser:browser:1.8.0")
    implementation("io.coil-kt:coil-compose:2.7.0")

    // In-app video/audio preview. 1.11 needs Kotlin 2.2; stay on 1.10 until the Kotlin plugin moves.
    implementation("androidx.media3:media3-exoplayer:1.10.1")
    implementation("androidx.media3:media3-ui:1.10.1")
    // Fylvo: media3 asks for 33.3.1, which has GHSA-xxph-c9ww-hj94.
    constraints {
        implementation("com.google.guava:guava:33.7.2-android")
    }

    testImplementation("junit:junit:4.13.2")
    testImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-test:1.9.0")
    testImplementation("org.robolectric:robolectric:4.14.1")
    testImplementation("androidx.work:work-testing:2.10.0")

}

pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        // Google's copy of Maven Central, which itself often refuses the large files of Robolectric to CI (429).
        maven("https://maven-central.storage-download.googleapis.com/maven2/") {
            content { includeGroup("org.robolectric") }
        }
        google()
        mavenCentral()
    }
}

rootProject.name = "fylvo-android"
include(":app")

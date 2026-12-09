import { copyFileSync, mkdirSync } from "node:fs";
import path from "node:path";
import type { ConfigContext, ExpoConfig } from "expo/config";
import { AndroidConfig, withAndroidManifest, withAppBuildGradle, withDangerousMod } from "expo/config-plugins";

// Release builds set FORGE_MOBILE_VERSION to the Forge release, for example v0.4.0.
export default ({ config }: ConfigContext): ExpoConfig => {
  const release = process.env.FORGE_MOBILE_VERSION;
  if (!release) return withAndroidNative(config as ExpoConfig);
  const version = release.replace(/^v/, "");
  return withAndroidNative({
    ...(config as ExpoConfig),
    version,
    android: { ...config.android, versionCode: androidVersionCode(version) },
  });
};

function withAndroidNative(config: ExpoConfig): ExpoConfig {
  return withKennLinks(withWebAssets(config));
}

// Package the web UI that scripts/build-web.mjs writes to assets/android as APK
// assets; the patched WebView client serves them under /__forge_app__/.
const webAssets = 'android.sourceSets.main.assets.srcDirs += file("../../assets/android")';

function withWebAssets(config: ExpoConfig): ExpoConfig {
  return withAppBuildGradle(config, (gradle) => {
    if (!gradle.modResults.contents.includes(webAssets)) gradle.modResults.contents += `\n${webAssets}\n`;
    return gradle;
  });
}

// kenn:// links go to native/KennLinkActivity.kt, which forwards them
// from a work-profile copy of the app to the personal copy when Android allows
// it, and otherwise opens them in MainActivity.
const linkActivity = "KennLinkActivity";
// The release build's lint check then fails on a call that needs a newer
// Android than minSdk without a version check, instead of a crash on older phones.
const newApiLint = 'android.lint.fatal.add("NewApi")';

function withKennLinks(config: ExpoConfig): ExpoConfig {
  const withLint = withAppBuildGradle(config, (gradle) => {
    if (!gradle.modResults.contents.includes(newApiLint)) gradle.modResults.contents += `\n${newApiLint}\n`;
    return gradle;
  });
  const withActivity = withAndroidManifest(withLint, (manifest) => {
    AndroidConfig.Permissions.ensurePermission(manifest.modResults, "android.permission.INTERACT_ACROSS_PROFILES");
    const application = AndroidConfig.Manifest.getMainApplicationOrThrow(manifest.modResults);
    const activities = (application.activity ?? []).filter((activity) => activity.$["android:name"] !== `.${linkActivity}`);
    activities.push({
      $: {
        "android:name": `.${linkActivity}`,
        "android:exported": "true",
        "android:excludeFromRecents": "true",
        "android:noHistory": "true",
        "android:theme": "@android:style/Theme.NoDisplay",
      },
      "intent-filter": [
        {
          action: [{ $: { "android:name": "android.intent.action.VIEW" } }],
          category: [
            { $: { "android:name": "android.intent.category.BROWSABLE" } },
            { $: { "android:name": "android.intent.category.DEFAULT" } },
          ],
          data: [{ $: { "android:scheme": "kenn", "android:host": "kenn-forge" } }],
        },
      ],
    });
    application.activity = activities;
    return manifest;
  });
  return withDangerousMod(withActivity, [
    "android",
    (native) => {
      const { projectRoot, platformProjectRoot } = native.modRequest;
      const sources = path.join(platformProjectRoot, "app/src/main/java/io/kenn/forge/mobile");
      mkdirSync(sources, { recursive: true });
      copyFileSync(path.join(projectRoot, `native/${linkActivity}.kt`), path.join(sources, `${linkActivity}.kt`));
      return native;
    },
  ]);
}

// Android installs an update only when its versionCode is higher, so each
// MAJOR.MINOR.PATCH release maps to MAJOR * 1,000,000 + MINOR * 1,000 + PATCH.
export function androidVersionCode(version: string): number {
  const match = /^(\d+)\.(\d+)\.(\d+)(?:-[0-9A-Za-z.-]+)?$/.exec(version);
  if (!match) throw new Error(`FORGE_MOBILE_VERSION must be MAJOR.MINOR.PATCH, got ${JSON.stringify(version)}`);
  const [major, minor, patch] = match.slice(1).map(Number);
  if (minor > 999 || patch > 999) throw new Error(`Minor and patch versions must be below 1000, got ${version}`);
  const code = major * 1_000_000 + minor * 1_000 + patch;
  if (code < 1) throw new Error(`Android versionCode must be positive, got ${version}`);
  return code;
}

#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP_NAME="Claude Switch"
BIN_NAME="claude-account-switcher"
BUNDLE_ID="io.github.ajjs1ajjs.claude-switch"

VERSION="${1:-$(sed -nE 's/^(const|var) version = "(.*)"/\2/p' "${ROOT_DIR}/main.go")}"
VERSION="${VERSION#v}"
if [[ -z "${VERSION}" ]]; then
  echo "Could not determine version from main.go" >&2
  exit 1
fi

DIST_DIR="${ROOT_DIR}/dist"
APP_BUNDLE="${DIST_DIR}/${APP_NAME}.app"
DMG_STAGING="${DIST_DIR}/dmg-staging"
ICONSET_DIR="${DIST_DIR}/AppIcon.iconset"
DMG_NAME="claude-account-switcher-macos-arm64.dmg"
DMG_OUT="${DIST_DIR}/${DMG_NAME}"
SUM_OUT="${DMG_OUT}.sha256"

echo "Building ${APP_NAME} v${VERSION} for macOS Apple Silicon (arm64)..."
rm -rf "${APP_BUNDLE}" "${DMG_STAGING}" "${ICONSET_DIR}" "${DMG_OUT}" "${SUM_OUT}"
mkdir -p "${APP_BUNDLE}/Contents/MacOS" "${APP_BUNDLE}/Contents/Resources"

if [[ -n "${PREBUILT_BIN:-}" && -f "${PREBUILT_BIN}" ]]; then
  echo "Using prebuilt binary ${PREBUILT_BIN}..."
  cp "${PREBUILT_BIN}" "${APP_BUNDLE}/Contents/MacOS/${BIN_NAME}"
  chmod 0755 "${APP_BUNDLE}/Contents/MacOS/${BIN_NAME}"
else
  (
    cd "${ROOT_DIR}"
    export MACOSX_DEPLOYMENT_TARGET="${MACOSX_DEPLOYMENT_TARGET:-13.0}"
    CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 \
      CGO_CFLAGS="-mmacosx-version-min=${MACOSX_DEPLOYMENT_TARGET}" \
      CGO_CXXFLAGS="-mmacosx-version-min=${MACOSX_DEPLOYMENT_TARGET}" \
      CGO_LDFLAGS="-mmacosx-version-min=${MACOSX_DEPLOYMENT_TARGET}" \
      go build \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o "${APP_BUNDLE}/Contents/MacOS/${BIN_NAME}" \
      .
  )
fi

if [[ -f "${ROOT_DIR}/winres/icon.png" ]]; then
  echo "Generating AppIcon.icns from winres/icon.png..."
  mkdir -p "${ICONSET_DIR}"
  sips -z 16 16     "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_16x16.png" >/dev/null
  sips -z 32 32     "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_16x16@2x.png" >/dev/null
  sips -z 32 32     "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_32x32.png" >/dev/null
  sips -z 64 64     "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_32x32@2x.png" >/dev/null
  sips -z 128 128   "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_128x128.png" >/dev/null
  sips -z 256 256   "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_128x128@2x.png" >/dev/null
  sips -z 256 256   "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_256x256.png" >/dev/null
  sips -z 512 512   "${ROOT_DIR}/winres/icon.png" --out "${ICONSET_DIR}/icon_256x256@2x.png" >/dev/null
  iconutil -c icns "${ICONSET_DIR}" -o "${APP_BUNDLE}/Contents/Resources/AppIcon.icns"
  rm -rf "${ICONSET_DIR}"
fi

cat > "${APP_BUNDLE}/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>en</string>
  <key>CFBundleDisplayName</key>
  <string>${APP_NAME}</string>
  <key>CFBundleExecutable</key>
  <string>${BIN_NAME}</string>
  <key>CFBundleIconFile</key>
  <string>AppIcon</string>
  <key>CFBundleIdentifier</key>
  <string>${BUNDLE_ID}</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>${APP_NAME}</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>${VERSION}</string>
  <key>CFBundleVersion</key>
  <string>${VERSION}</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>LSUIElement</key>
  <true/>
  <key>NSAppleEventsUsageDescription</key>
  <string>Claude Switch asks Claude to quit cleanly before switching accounts.</string>
  <key>NSHighResolutionCapable</key>
  <true/>
  <key>NSHumanReadableCopyright</key>
  <string>Modified fork; original Copyright 2026 SnlperStripes, Apache License 2.0</string>
</dict>
</plist>
EOF

echo "Ad-hoc signing ${APP_BUNDLE}..."
codesign --force --deep --sign - "${APP_BUNDLE}"
codesign --verify --deep --strict "${APP_BUNDLE}"

ARCHS="$(lipo -archs "${APP_BUNDLE}/Contents/MacOS/${BIN_NAME}")"
if [[ "${ARCHS}" != *arm64* ]]; then
  echo "Expected arm64 architecture in binary, got: ${ARCHS}" >&2
  exit 1
fi

BUILT_VER="$("${APP_BUNDLE}/Contents/MacOS/${BIN_NAME}" --version)"
if [[ "${BUILT_VER}" != "${VERSION}" ]]; then
  echo "Expected version ${VERSION}, got: ${BUILT_VER}" >&2
  exit 1
fi

echo "Packaging ${DMG_OUT}..."
mkdir -p "${DMG_STAGING}"
cp -R "${APP_BUNDLE}" "${DMG_STAGING}/${APP_NAME}.app"
ln -s /Applications "${DMG_STAGING}/Applications"

cat > "${DMG_STAGING}/README-INSTALL.txt" <<EOF
Claude Switch v${VERSION} — macOS (Apple Silicon / arm64)
=========================================================
1. Drag "Claude Switch.app" into the Applications folder.
2. This build is ad-hoc signed (no Apple Developer ID). Run once in Terminal
   if macOS blocks the first launch:
     xattr -cr "/Applications/Claude Switch.app"
3. Launch "Claude Switch" from Applications. On first start, macOS asks
   once whether it may read "Claude Safe Storage" from your Keychain.
EOF

hdiutil create \
  -volname "${APP_NAME} ${VERSION}" \
  -srcfolder "${DMG_STAGING}" \
  -ov \
  -format UDZO \
  "${DMG_OUT}" >/dev/null

rm -rf "${DMG_STAGING}"

(
  cd "${DIST_DIR}"
  shasum -a 256 "${DMG_NAME}" > "${DMG_NAME}.sha256"
)

echo "Done!"
ls -lh "${DMG_OUT}"
cat "${SUM_OUT}"

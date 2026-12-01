#!/bin/sh
# Builds the Android APK into $1 (default dist/) without Gradle: the app is
# a few plain-framework classes, so aapt2, javac, d8 and apksigner suffice.
# Run from the repo root. Needs ANDROID_HOME (build-tools + a platform),
# a JDK, Go, and for 32-bit ARM and x86_64 the NDK (ANDROID_NDK_HOME).
#
# Signing: SALLYPORT_KEYSTORE (PKCS12 file), SALLYPORT_KEYSTORE_PASS and
# SALLYPORT_KEY_ALIAS (default "sallyport"). Without them a throwaway key
# is made, and such an APK cannot upgrade one signed with the real key.
set -eu
out=$(mkdir -p "${1:-dist}" && cd "${1:-dist}" && pwd)
ver=${VERSION:-0.0.0}
ver=${ver#v}
code=${VERSION_CODE:-1}
src=clients/android
BT=$(ls -d "$ANDROID_HOME"/build-tools/* | sort -V | tail -1)
# A stable platform, preferring the target SDK; not a preview one.
PLATFORM=${ANDROID_PLATFORM:-}
if [ -z "$PLATFORM" ]; then
	PLATFORM=$(ls -d "$ANDROID_HOME"/platforms/android-* | grep -E '/android-[0-9]+$' | sort -V | tail -1)
	[ -d "$ANDROID_HOME/platforms/android-35" ] && PLATFORM=$ANDROID_HOME/platforms/android-35
fi
JAR=$PLATFORM/android.jar
NDK=${ANDROID_NDK_HOME:-${ANDROID_NDK_LATEST_HOME:-}}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
echo "build-tools $BT, platform $JAR"

# The Go core, as lib/<abi>/libsallyport.so so the installer unpacks it
# into the app's native library directory, where it may be executed.
gobuild() { # abi goarch [cc]
	mkdir -p "$work/apk/lib/$1"
	if [ -n "${3:-}" ]; then
		CGO_ENABLED=1 CC="$3" GOOS=android GOARCH=$2 GOARM=7 go build -trimpath \
			-ldflags "-s -w -X main.version=$ver" -o "$work/apk/lib/$1/libsallyport.so" ./cmd/sallyport
	else
		CGO_ENABLED=0 GOOS=android GOARCH=$2 go build -trimpath \
			-ldflags "-s -w -X main.version=$ver" -o "$work/apk/lib/$1/libsallyport.so" ./cmd/sallyport
	fi
}
gobuild arm64-v8a arm64
if [ -n "$NDK" ]; then
	TC=$NDK/toolchains/llvm/prebuilt/linux-x86_64/bin
	gobuild armeabi-v7a arm "$TC/armv7a-linux-androideabi24-clang"
	gobuild x86_64 amd64 "$TC/x86_64-linux-android24-clang"
else
	echo "no NDK: arm64-v8a only"
fi

"$BT/aapt2" compile --dir "$src/res" -o "$work/res.zip"
"$BT/aapt2" link -o "$work/base.apk" -I "$JAR" --manifest "$src/AndroidManifest.xml" \
	--java "$work/gen" --min-sdk-version 24 --target-sdk-version 35 \
	--version-code "$code" --version-name "$ver" "$work/res.zip"

mkdir -p "$work/classes" "$work/dex"
# core-lambda-stubs.jar has what lambdas compile against; d8 desugars them.
javac -encoding UTF-8 -source 8 -target 8 -bootclasspath "$JAR:$BT/core-lambda-stubs.jar" -Xlint:-options \
	-d "$work/classes" $(find "$src/src" "$work/gen" -name '*.java')
"$BT/d8" --release --min-api 24 --lib "$JAR" --output "$work/dex" $(find "$work/classes" -name '*.class')

cp "$work/base.apk" "$work/unsigned.apk"
(cd "$work/dex" && zip -q "$work/unsigned.apk" classes.dex)
(cd "$work/apk" && zip -q -r "$work/unsigned.apk" lib)
"$BT/zipalign" -p -f 4 "$work/unsigned.apk" "$work/aligned.apk"

ks=${SALLYPORT_KEYSTORE:-}
pass=${SALLYPORT_KEYSTORE_PASS:-}
alias=${SALLYPORT_KEY_ALIAS:-sallyport}
if [ -z "$ks" ]; then
	echo "WARNING: no SALLYPORT_KEYSTORE, signing with a throwaway key"
	ks=$work/throwaway.p12
	pass=throwaway
	keytool -genkeypair -keystore "$ks" -storetype PKCS12 -storepass "$pass" -alias "$alias" \
		-keyalg RSA -keysize 2048 -validity 3650 -dname CN=throwaway >/dev/null 2>&1
fi
name=Sallyport-$ver.apk
SALLYPORT_KEYSTORE_PASS=$pass "$BT/apksigner" sign --ks "$ks" --ks-type PKCS12 \
	--ks-pass env:SALLYPORT_KEYSTORE_PASS --ks-key-alias "$alias" --out "$out/$name" "$work/aligned.apk"
"$BT/apksigner" verify --print-certs "$out/$name" | grep -E 'Signer #1 certificate (DN|SHA-256)'
ls -l "$out/$name"

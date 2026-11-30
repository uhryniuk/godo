#!/bin/sh
# update-tap.sh <version> — render Formula/godo.rb for a godo release and
# push it to uhryniuk/homebrew-tap (#61). Run AFTER the goreleaser
# release publishes: reads sha256s from the GitHub release assets.
#
#   scripts/update-tap.sh v1.7.0
#
# Auth: uses `gh` (must be authenticated with push access to the tap).
set -eu

VERSION="${1:?usage: update-tap.sh <version>}"
REPO="uhryniuk/godo"
TAP_REPO="uhryniuk/homebrew-tap"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# goreleaser publishes checksums.txt (asset names use {{ .Version }},
# i.e. the tag WITHOUT the leading v). Verify local hashes against it
# — never trust the download alone.
VER_SHORT="${VERSION#v}"
gh release download "${VERSION}" --repo "${REPO}" \
  --pattern "godo_${VER_SHORT}_checksums.txt" --dir "${WORK}"
CHECKSUMS="${WORK}/godo_${VER_SHORT}_checksums.txt"
[ -f "${CHECKSUMS}" ] || { echo "checksums.txt missing from release" >&2; exit 1; }

sha_for() {
  grep "godo_${VER_SHORT}_$1.tar.gz" "${CHECKSUMS}" | cut -d' ' -f1
}
SHA_DARWIN_AMD64=$(sha_for darwin_amd64)
SHA_DARWIN_ARM64=$(sha_for darwin_arm64)
SHA_LINUX_AMD64=$(sha_for linux_amd64)
SHA_LINUX_ARM64=$(sha_for linux_arm64)
for pair in "darwin_amd64:${SHA_DARWIN_AMD64}" "darwin_arm64:${SHA_DARWIN_ARM64}" \
            "linux_amd64:${SHA_LINUX_AMD64}" "linux_arm64:${SHA_LINUX_ARM64}"; do
  plat="${pair%%:*}"; sha="${pair##*:}"
  [ -n "${sha}" ] || { echo "no sha256 for ${plat} in checksums.txt" >&2; exit 1; }
done

VER="${VERSION#v}"
FORMULA="${WORK}/godo.rb"
cat > "${FORMULA}" <<EOF
class Godo < Formula
  desc "Process supervisor for agents and humans — PTYs, attach, readiness, cron"
  homepage "https://github.com/uhryniuk/godo"
  version "${VER}"
  license "MIT"

  on_macos do
    if Hardware::CPU.intel?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VER_SHORT}_darwin_amd64.tar.gz"
      sha256 "${SHA_DARWIN_AMD64}"
    end
    if Hardware::CPU.arm?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VER_SHORT}_darwin_arm64.tar.gz"
      sha256 "${SHA_DARWIN_ARM64}"
    end
  end

  on_linux do
    if Hardware::CPU.intel?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VER_SHORT}_linux_amd64.tar.gz"
      sha256 "${SHA_LINUX_AMD64}"
    end
    if Hardware::CPU.arm?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VER_SHORT}_linux_arm64.tar.gz"
      sha256 "${SHA_LINUX_ARM64}"
    end
  end

  def install
    bin.install "godo"
    (bash_completion/"godo").write Utils.safe_popen_read("#{bin}/godo", "completion", "bash")
    (zsh_completion/"_godo").write Utils.safe_popen_read("#{bin}/godo", "completion", "zsh")
    (fish_completion/"godo.fish").write Utils.safe_popen_read("#{bin}/godo", "completion", "fish")
  end

  test do
    # godo has no --version flag (unknown args are job specs); --help
    # carries the version line.
    assert_match "run", shell_output("#{bin}/godo --help")
  end
end
EOF

# Push to the tap.
CLONE="${WORK}/tap"
gh repo clone "${TAP_REPO}" "${CLONE}" -- --depth 1
mkdir -p "${CLONE}/Formula"
cp "${FORMULA}" "${CLONE}/Formula/godo.rb"
cd "${CLONE}"
git add Formula/godo.rb
if git diff --cached --quiet; then
  echo "formula unchanged; nothing to push" >&2
  exit 0
fi
git -c user.name="Dylan" -c user.email="dylan@uhryniuk.dev" \
  commit -m "godo ${VERSION}"
git push origin HEAD
echo "tap updated: brew install ${TAP_REPO#*/}/godo -> ${TAP_REPO}/godo" >&2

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

# Fetch release asset checksums (goreleaser publishes .tar.gz per platform).
for asset in "godo_${VERSION}_darwin_amd64.tar.gz" \
             "godo_${VERSION}_darwin_arm64.tar.gz" \
             "godo_${VERSION}_linux_amd64.tar.gz" \
             "godo_${VERSION}_linux_arm64.tar.gz"; do
  url="https://github.com/${REPO}/releases/download/${VERSION}/${asset}"
  echo "downloading ${asset}..." >&2
  gh release download "${VERSION}" --repo "${REPO}" --pattern "${asset}" --dir "${WORK}"
done

SHA_DARWIN_AMD64=$(shasum -a 256 "${WORK}/godo_${VERSION}_darwin_amd64.tar.gz" | cut -d' ' -f1)
SHA_DARWIN_ARM64=$(shasum -a 256 "${WORK}/godo_${VERSION}_darwin_arm64.tar.gz" | cut -d' ' -f1)
SHA_LINUX_AMD64=$(shasum -a 256 "${WORK}/godo_${VERSION}_linux_amd64.tar.gz" | cut -d' ' -f1)
SHA_LINUX_ARM64=$(shasum -a 256 "${WORK}/godo_${VERSION}_linux_arm64.tar.gz" | cut -d' ' -f1)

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
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VERSION}_darwin_amd64.tar.gz"
      sha256 "${SHA_DARWIN_AMD64}"
    end
    if Hardware::CPU.arm?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VERSION}_darwin_arm64.tar.gz"
      sha256 "${SHA_DARWIN_ARM64}"
    end
  end

  on_linux do
    if Hardware::CPU.intel?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VERSION}_linux_amd64.tar.gz"
      sha256 "${SHA_LINUX_AMD64}"
    end
    if Hardware::CPU.arm?
      url "https://github.com/${REPO}/releases/download/${VERSION}/godo_${VERSION}_linux_arm64.tar.gz"
      sha256 "${SHA_LINUX_ARM64}"
    end
  end

  def install
    bin.install "godo"
    bash_output = Utils.safe_popen_read("\#{bin}/godo", "completion", "bash")
    (bash/"godo").write bash_output
    zsh_output = Utils.safe_popen_read("\#{bin}/godo", "completion", "zsh")
    (zsh/"_godo").write zsh_output
    fish_output = Utils.safe_popen_read("\#{bin}/godo", "completion", "fish")
    (fish/"godo.fish").write fish_output
  end

  test do
    system "\#{bin}/godo", "--version"
    assert_match "run", shell_output("\#{bin}/godo", "--help")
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

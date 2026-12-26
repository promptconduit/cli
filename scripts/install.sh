#!/bin/bash
#
# PromptConduit CLI Installer
#
# Usage:
#   curl -fsSL https://promptconduit.dev/install | bash
#   curl -fsSL https://promptconduit.dev/install | bash -s -- YOUR_API_KEY
#
# Environment variables:
#   PROMPTCONDUIT_VERSION - Install a specific version (default: latest)
#   PROMPTCONDUIT_INSTALL_DIR - Installation directory (default: /usr/local/bin)
#   PC_CAMPAIGN - <source>/<campaign> the command was copied under (set by promptconduit.dev)
#

set -e

# Configuration
REPO="promptconduit/cli"
BINARY_NAME="promptconduit"
DEFAULT_INSTALL_DIR="/usr/local/bin"
GITHUB_API="https://api.github.com"

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

info() {
    echo -e "${GREEN}[INFO]${NC} $1"
}

warn() {
    echo -e "${YELLOW}[WARN]${NC} $1"
}

error() {
    # stderr, so a failure inside $(...) is still visible to the user
    echo -e "${RED}[ERROR]${NC} $1" >&2
    exit 1
}

# Detect OS and architecture
detect_platform() {
    local os arch

    case "$(uname -s)" in
        Linux*)  os="linux" ;;
        Darwin*) os="darwin" ;;
        MINGW*|MSYS*|CYGWIN*) os="windows" ;;
        *) error "Unsupported operating system: $(uname -s)" ;;
    esac

    case "$(uname -m)" in
        x86_64|amd64) arch="amd64" ;;
        arm64|aarch64) arch="arm64" ;;
        *) error "Unsupported architecture: $(uname -m)" ;;
    esac

    echo "${os}_${arch}"
}

# Get the latest version from GitHub
get_latest_version() {
    local version url
    # Follow the github.com/.../releases/latest redirect to .../tag/vX.Y.Z.
    # Unlike api.github.com this is not rate-limited per IP (60/h), which
    # breaks installs from shared IPs (CI runners, office NAT).
    url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)
    case "$url" in
        */tag/v*) version="${url##*/tag/v}" ;;
    esac

    # Fallback: the REST API (rate-limited, but works where redirects are blocked).
    if [ -z "$version" ]; then
        version=$(curl -fsS "${GITHUB_API}/repos/${REPO}/releases/latest" 2>/dev/null | grep '"tag_name":' | sed -E 's/.*"v([^"]+)".*/\1/' || true)
    fi

    if [ -z "$version" ]; then
        error "Failed to get latest version from GitHub (set PROMPTCONDUIT_VERSION to install a specific version)"
    fi

    echo "$version"
}

# Download and install the binary
install_binary() {
    local version="$1"
    local platform="$2"
    local install_dir="$3"

    local ext="tar.gz"
    if [[ "$platform" == windows_* ]]; then
        ext="zip"
    fi

    local filename="${BINARY_NAME}_${version}_${platform}.${ext}"
    local download_url="https://github.com/${REPO}/releases/download/v${version}/${filename}"

    info "Downloading ${BINARY_NAME} v${version} for ${platform}..."

    local tmp_dir
    tmp_dir=$(mktemp -d)
    trap "rm -rf $tmp_dir" EXIT

    if ! curl -fsSL "$download_url" -o "${tmp_dir}/${filename}"; then
        error "Failed to download from ${download_url}"
    fi

    info "Extracting..."
    cd "$tmp_dir"

    if [[ "$ext" == "tar.gz" ]]; then
        tar -xzf "$filename"
    else
        unzip -q "$filename"
    fi

    # Install the binary
    local binary="${BINARY_NAME}"
    if [[ "$platform" == windows_* ]]; then
        binary="${BINARY_NAME}.exe"
    fi

    info "Installing to ${install_dir}/${binary}..."

    # Check if we need sudo
    if [ -w "$install_dir" ]; then
        mv "$binary" "${install_dir}/"
        chmod +x "${install_dir}/${binary}"
    else
        warn "Requires sudo to install to ${install_dir}"
        sudo mv "$binary" "${install_dir}/"
        sudo chmod +x "${install_dir}/${binary}"
    fi

    info "Successfully installed ${BINARY_NAME} v${version} to ${install_dir}/${binary}"
}

# Configure API key if provided, with the binary just installed: it may not be
# on PATH yet, or an older copy may come first.
configure_api_key() {
    local api_key="$1"
    local installed="$2"

    if [ -z "$api_key" ]; then
        return
    fi

    info "Configuring API key..."

    if "$installed" config set --api-key="$api_key"; then
        info "API key configured successfully!"
        return
    fi

    # Fallback if the binary can't run here: create the config file, but never
    # replace one that holds other settings.
    local config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/promptconduit"
    local config_file="$config_dir/config.json"
    if [ -e "$config_file" ]; then
        warn "Couldn't save the API key; ${config_file} was left as it is. Run: promptconduit login"
        return
    fi
    mkdir -p "$config_dir"
    (umask 077 && echo "{\"api_key\": \"$api_key\"}" > "$config_file")
    info "API key saved to $config_file"
}

# Remember the campaign the install command was copied under (PC_CAMPAIGN=<source>/<campaign>,
# added by promptconduit.dev when the visit came from a campaign link) in the config dir.
# `promptconduit login` adds it to the sign-in page URL (for 30 days) so that sign-up is
# credited to the campaign. Nothing is stored without it; an invalid value is ignored.
store_campaign() {
    local tag="${PC_CAMPAIGN:-}"
    if [ -z "$tag" ]; then
        return
    fi
    if ! [[ "$tag" =~ ^[a-z0-9][a-z0-9_.-]{0,63}/[a-z0-9][a-z0-9_.-]{0,63}$ ]]; then
        unset PC_CAMPAIGN
        return
    fi
    local config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/promptconduit"
    mkdir -p "$config_dir" 2>/dev/null && printf '%s\n' "$tag" > "$config_dir/campaign" 2>/dev/null || true
}

# Run the init wizard after install when in an interactive terminal
run_init_wizard() {
    local api_key="$1"

    if [ ! -t 0 ] || [ ! -t 1 ]; then
        return
    fi

    if ! command -v promptconduit &> /dev/null; then
        return
    fi

    info "Starting setup wizard..."
    echo ""

    if [ -n "$api_key" ]; then
        promptconduit init --yes
    else
        promptconduit init
    fi
}

# warn_if_shadowed: typed commands run the first promptconduit on PATH. If that
# isn't the binary just installed (e.g. an older root-owned copy in another
# directory), the user keeps running stale code without knowing.
warn_if_shadowed() {
    local installed="$1"
    local resolved
    resolved=$(command -v "$BINARY_NAME" 2>/dev/null || true)
    if [ -n "$resolved" ] && ! [ "$resolved" -ef "$installed" ]; then
        warn "Another ${BINARY_NAME} at ${resolved} comes first on your PATH,"
        warn "so typed commands will run it instead of the version just installed."
        warn "Remove it (e.g. sudo rm ${resolved}) or put $(dirname "$installed") earlier on PATH."
    fi
}

main() {
    local api_key="${1:-}"
    local version="${PROMPTCONDUIT_VERSION:-}"
    local install_dir="${PROMPTCONDUIT_INSTALL_DIR:-$DEFAULT_INSTALL_DIR}"

    echo ""
    echo "  PromptConduit CLI Installer"
    echo "  ============================"
    echo ""

    # Detect platform
    local platform
    platform=$(detect_platform)
    info "Detected platform: ${platform}"

    # Get version
    if [ -z "$version" ]; then
        info "Fetching latest version..."
        version=$(get_latest_version)
    fi
    info "Version: ${version}"

    # Create install directory if needed
    if [ ! -d "$install_dir" ]; then
        info "Creating install directory: ${install_dir}"
        if ! mkdir -p "$install_dir" 2>/dev/null; then
            warn "Requires sudo to create ${install_dir}"
            sudo mkdir -p "$install_dir"
        fi
    fi

    # Install
    install_binary "$version" "$platform" "$install_dir"
    local installed_bin="${install_dir}/${BINARY_NAME}"
    if [[ "$platform" == windows_* ]]; then
        installed_bin="${installed_bin}.exe" # matches install_binary's name
    fi
    warn_if_shadowed "$installed_bin"

    # Configure API key if provided
    configure_api_key "$api_key" "$installed_bin"

    # Remember the landing campaign, if the copied command carried one
    store_campaign

    # Run init wizard if interactive terminal and CLI is available
    run_init_wizard "$api_key"

    echo ""
    info "Installation complete!"
    echo ""

    if [ -n "$api_key" ]; then
        echo "  Next steps:"
        echo "    1. Restart your AI tools to activate hooks"
        echo "    2. Check status:     promptconduit status"
        echo "    3. Test connection:  promptconduit test"
    else
        echo "  Next steps:"
        echo "    1. Run setup wizard: promptconduit init"
        echo "       (or local-only:  promptconduit init --local-only)"
        echo "    2. Check status:     promptconduit status"
    fi
    echo ""
}

main "$@"

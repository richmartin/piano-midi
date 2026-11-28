#!/usr/bin/env bash
# Thin wrapper over trellis/_deploy.sh.
#
#   ./deploy.sh deployer@murdoch /opt/web-apps
#
# First builds Saxy's bar editor for the server (bin/barpencil, from the saxy2 commit pinned in
# ../.barpencil-version): the image copies it in, since the image build cannot reach that repo.

TRELLIS_APP_NAME="piano"
TRELLIS_ENV_PREFIX="PIANO"
TRELLIS_DEFAULT_PUBLISH_PORT="8630"

TRELLIS_RSYNC_EXTRA_EXCLUDES=(
	--exclude='/piano'
	--exclude='/data/'
	--exclude='/web-test/'
)

TRELLIS_EXTRA_PROBE_KEYS=(PIANO_BASE_URL PIANO_DEVICE_TOKEN PIANO_HANDOFF_TOKEN ZEUS_URL ZEUS_TOKEN)

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
"$HERE/../image/build-barpencil.sh" server || exit 1

source "$HERE/../trellis/_deploy.sh"
trellis_deploy "$@"

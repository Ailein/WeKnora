#!/bin/bash
# Nightly promotions sync for the Togather knowledge base: uploads the
# promotions/ files running today (Malaysia time) and deletes the ones that
# have ended. launchd runs it at 00:05 and 06:05 (install_promotions_job.sh);
# the 06:05 run catches a night when WeKnora was down.
#
# The WeKnora API key lives in the login keychain. Create it in WeKnora
# (设置 → API 信息 → API Keys → 创建 API Key) with only 检索知识库 + 写入知识库内容,
# scoped to the Togather knowledge base, then store it (prompts for the key):
#   security add-generic-password -U -s weknora-togather-promotions -a api-key -w
set -u
echo "=== $(date '+%Y-%m-%d %H:%M:%S %z') ==="
if ! key=$(security find-generic-password -s weknora-togather-promotions -a api-key -w 2>/dev/null); then
  echo "no API key in the login keychain (service weknora-togather-promotions); nothing synced"
  exit 1
fi
cd "$(dirname "$0")" || exit 1
WEKNORA_API_KEY="$key" exec /usr/bin/python3 setup.py --promotions-only --base-url http://127.0.0.1:8080 "$@"

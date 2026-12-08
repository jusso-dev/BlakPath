#!/usr/bin/env sh
set -eu

cd /app

mkdir -p /app/storage/app/private/evidence \
    /app/storage/app/private/quarantine \
    /app/storage/app/private/certificates \
    /app/storage/app/private/exports \
    /app/storage/app/public \
    /app/storage/logs \
    /app/storage/framework/sessions \
    /app/storage/framework/cache

case "${BLAKPATH_ROLE:-web}" in
    command)
        exec "$@"
        ;;
    scheduler)
        exec blakpath schedule:work
        ;;
    worker)
        exec blakpath queue:work --sleep=3
        ;;
    web)
        exec blakpath
        ;;
    *)
        echo "Unknown BLAKPATH_ROLE: ${BLAKPATH_ROLE}" >&2
        exit 1
        ;;
esac

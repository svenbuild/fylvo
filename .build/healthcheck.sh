# The health check of the image, for "healthcheck" in a compose file. The server writes its local
# address into the file, "-" for a Unix socket (nothing is checked then). Without the file it did
# not get that far; or it cannot be written, then nothing is checked either.
f="$FYLVO_HEALTH_FILE"
url=$(cat "$f" 2>/dev/null)
case "$url" in
-) ;;
"") ! (: > "$f.try" && rm "$f.try") 2>/dev/null ;;
*) wget -q -Y off -T 10 --no-check-certificate -O /dev/null "$url" ;;
esac

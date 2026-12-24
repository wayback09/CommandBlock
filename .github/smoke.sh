#!/usr/bin/env bash
# Starts the packaged app, waits until its window is drawn, and takes a picture.
set -u
case "$RUNNER_OS" in
  Windows) app=$(ls build/windows-amd64/CommandBlock.exe); data="$APPDATA" ;;
  macOS)   app=$(ls build/darwin-*/CommandBlock.app/Contents/MacOS/*); data="$HOME/Library" ;;
  *)       app=build/linux-amd64/commandblock; data="$HOME/.config" ;;
esac
"$app" > app-output.txt 2>&1 &
pid=$!
log=""
for _ in $(seq 40); do
  sleep 1
  log=$(find "$data" -name commandblock.log 2>/dev/null | head -1)
  [ -n "$log" ] && grep -q 'opened /' "$log" && break
done
sleep 5
case "$RUNNER_OS" in
  Windows) powershell -NoProfile -Command 'Add-Type -AssemblyName System.Windows.Forms,System.Drawing; $b=[System.Windows.Forms.Screen]::PrimaryScreen.Bounds; $i=New-Object System.Drawing.Bitmap $b.Width,$b.Height; [System.Drawing.Graphics]::FromImage($i).CopyFromScreen(0,0,0,0,$i.Size); $i.Save("smoke.png")' ;;
  macOS)   screencapture -x smoke.png ;;
  *)       import -window root smoke.png ;;
esac
cat app-output.txt
[ -n "$log" ] && cat "$log"
if ! kill -0 "$pid" 2>/dev/null; then echo "The app stopped by itself"; exit 1; fi
kill "$pid"
[ -n "$log" ] && grep -q 'opened /' "$log" || { echo "The app never drew its window"; exit 1; }

# Runs the whole browser-driven rehearsal from ONE PowerShell window. A headless Chromium on hop-new
# clicks through the selection page, the review screen, pairing and the cutover approvals, then the
# usual data checks run. Nothing to click, nothing to type. It starts from a clean slate on the two
# throwaway VMs (it rolls the previous migration back first). It deletes no VM.
#
#   powershell -ExecutionPolicy Bypass -File .\rehearsal\e2e\run-on-windows.ps1
#
# Needs hop-old and hop-new running, the seed done on hop-old (seed-old.sh), and the Linux binary
# `hopover` in the repository folder. It copies the folder rehearsal\ and the binary to both VMs.
$ErrorActionPreference = "Continue"
function Vm([string]$vm, [string]$cmd) { (& multipass exec $vm -- bash -c $cmd 2>&1 | Out-String).Trim() }
function Ip([string]$vm) {
  $t = (& multipass info $vm | Out-String)
  if ($t -match 'IPv4:\s+(\d+\.\d+\.\d+\.\d+)') { return $Matches[1] }
  throw "cannot find the address of $vm (is it running? try: multipass list)"
}
if (-not (Test-Path .\rehearsal\e2e\e2e.sh) -or -not (Test-Path .\hopover)) { throw "run this from the repository folder (it must contain rehearsal\ and the Linux binary hopover)" }
$oldIp = Ip "hop-old"; $newIp = Ip "hop-new"
Write-Host "OLD $oldIp   NEW $newIp`n"
$want = "4161892c052c5654ac1deb8ced67b51d7e906c23a4590d316e4feffa61184d4d"
$have = (Get-FileHash .\hopover -Algorithm SHA256).Hash.ToLower()
if ($have -ne $want) { throw "E:\hopover\hopover is an old build ($($have.Substring(0,8))...). Replace it with the file I sent last (it starts with 4161892c) and run this again." }

Write-Host "== Copying the kit and the binary to both VMs"
foreach ($vm in "hop-old", "hop-new") {
  # a hopover left running by the previous run would keep the binary busy and block the copy
  Vm $vm "sudo pkill -f '[h]opover (select|watch|pair|scan)'; sleep 1; rm -rf /home/ubuntu/rehearsal" | Out-Null
  & multipass transfer -r .\rehearsal "${vm}:/home/ubuntu/" | Out-Null
  & multipass transfer .\hopover "${vm}:/home/ubuntu/hopover" | Out-Null
  Vm $vm "find /home/ubuntu/rehearsal -type f \( -name '*.sh' -o -name '*.js' -o -name '*.env' \) -exec sed -i 's/\r$//' {} + ; chmod +x /home/ubuntu/rehearsal/*.sh /home/ubuntu/rehearsal/e2e/*.sh /home/ubuntu/hopover" | Out-Null
}

Write-Host "== NEW needs to log in to OLD (a throw-away key; the VMs are deleted afterwards)"
Vm "hop-new" "sudo test -f /root/hopover_key || sudo ssh-keygen -t ed25519 -f /root/hopover_key -N '' -q" | Out-Null
$pub = Vm "hop-new" "sudo cat /root/hopover_key.pub"
Vm "hop-old" "mkdir -p ~/.ssh; grep -qF '$pub' ~/.ssh/authorized_keys || echo '$pub' >> ~/.ssh/authorized_keys" | Out-Null

Write-Host "== The fake secrets file and expected counts must be on NEW (they were made on OLD by the seed)"
Vm "hop-old" "sudo cp /root/rehearsal-expected.env /root/rehearsal-canaries.txt /home/ubuntu/ && sudo chown ubuntu:ubuntu /home/ubuntu/rehearsal-expected.env /home/ubuntu/rehearsal-canaries.txt" | Out-Null
foreach ($f in "rehearsal-expected.env", "rehearsal-canaries.txt") {
  & multipass transfer "hop-old:/home/ubuntu/$f" . | Out-Null
  & multipass transfer ".\$f" "hop-new:/home/ubuntu/$f" | Out-Null
}

Write-Host "`n== Running the end-to-end rehearsal on hop-new (this takes about 10-15 minutes the first time: it installs Chromium)`n"
& multipass exec hop-new -- sudo env OLD_IP=$oldIp NEW_IP=$newIp bash /home/ubuntu/rehearsal/e2e/e2e.sh --i-am-on-a-throwaway-server
$code = $LASTEXITCODE

Write-Host "`n== Copying the screenshots and results back"
Remove-Item -Recurse -Force .\e2e-shots -ErrorAction SilentlyContinue
& multipass transfer -r "hop-new:/home/ubuntu/e2e-shots" . | Out-Null
if (Test-Path .\e2e-shots) { Write-Host "Saved in $(Resolve-Path .\e2e-shots)" } else { Write-Host "No screenshots were made (the run stopped early; see the output above)" }
if ($code -eq 0) { Write-Host "E2E: ALL PASS" -ForegroundColor Green } else { Write-Host "E2E: FAILED (exit $code). Send me this whole output and e2e-shots\all-results.txt" -ForegroundColor Red }
exit $code

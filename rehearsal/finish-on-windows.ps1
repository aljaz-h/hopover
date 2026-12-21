# Finishes the rehearsal from ONE PowerShell window, using Multipass on your own PC:
#   - the pairing test (code, matching fingerprint, report received, used code refused, port closed)
#   - the evidence files (evidence-new.txt, evidence-old.txt), copied back to this folder
# It does not delete the VMs. Run it from the repository folder:
#   powershell -ExecutionPolicy Bypass -File .\rehearsal\finish-on-windows.ps1
# Needs: hop-old and hop-new running, the earlier steps done (report.json and
# rehearsal-canaries.txt in /home/ubuntu on both).
# "Continue": in Windows PowerShell 5.1, "Stop" turns harmless stderr text of native commands into errors.
$ErrorActionPreference = "Continue"
$fail = 0
function Ok($m)  { Write-Host "PASS  $m" -ForegroundColor Green }
function Bad($m) { Write-Host "FAIL  $m" -ForegroundColor Red; $script:fail = 1 }
function Vm([string]$vm, [string]$cmd) { (& multipass exec $vm -- bash -c $cmd 2>&1 | Out-String).Trim() }
function Ip([string]$vm) {
  $t = (& multipass info $vm | Out-String)
  if ($t -match 'IPv4:\s+(\d+\.\d+\.\d+\.\d+)') { return $Matches[1] }
  throw "cannot find the address of $vm (is it running? try: multipass list)"
}

if (-not (Test-Path .\rehearsal\pair-old.sh)) { throw "run this from the repository folder (the one that contains rehearsal\)" }
$oldIp = Ip "hop-old"; $newIp = Ip "hop-new"
Write-Host "OLD $oldIp   NEW $newIp`n"

# 1. helpers onto the VMs (and Unix line endings, in case Windows changed them)
foreach ($f in "pair-new-start.sh", "pair-new-check.sh") { & multipass transfer ".\rehearsal\$f" "hop-new:/home/ubuntu/rehearsal/$f" | Out-Null }
& multipass transfer ".\rehearsal\pair-old.sh" "hop-old:/home/ubuntu/rehearsal/pair-old.sh" | Out-Null
Vm "hop-new" "sed -i 's/\r$//' /home/ubuntu/rehearsal/*.sh; chmod +x /home/ubuntu/rehearsal/*.sh" | Out-Null
Vm "hop-old" "sed -i 's/\r$//' /home/ubuntu/rehearsal/*.sh; chmod +x /home/ubuntu/rehearsal/*.sh" | Out-Null

# 2. pairing: open on NEW
Write-Host "== Pairing test"
$o = Vm "hop-new" "bash /home/ubuntu/rehearsal/pair-new-start.sh"
if ($o -match 'CODE (HOP1-[A-Z0-9-]+)') { $code = $Matches[1] } else { Bad "pairing did not open on NEW:`n$o"; exit 1 }
$newFp = ""; if ($o -match 'FINGERPRINT ([0-9A-F ]+)') { $newFp = $Matches[1].Trim() }
Ok "pairing opened on NEW (fingerprint $newFp)"

# 3. OLD joins with the code (kept in a private file, never on a command line)
Vm "hop-old" "umask 077; printf '%s' '$code' > /home/ubuntu/code.txt" | Out-Null
$j = Vm "hop-old" "bash /home/ubuntu/rehearsal/pair-old.sh join ${newIp}:8686"
Write-Host $j
$oldFp = ""; if ($j -match '(?m)^\s+([0-9A-F]{4}(?: [0-9A-F]{4}){7})\s*$') { $oldFp = $Matches[1] }
if ($oldFp -ne "" -and $oldFp -eq $newFp) { Ok "both sides show the same fingerprint" } else { Bad "fingerprints differ or are missing (NEW '$newFp', OLD '$oldFp')" }
if ($j -match 'RESULT first=(\d+) second=(\d+)') {
  if ($Matches[1] -eq "124") { Ok "OLD paired and kept reporting until the timeout" } else { Bad "OLD did not pair (exit $($Matches[1]))" }
  if ($Matches[2] -ne "124" -and $Matches[2] -ne "0") { Ok "the same code was refused the second time" } else { Bad "the used code was NOT refused (exit $($Matches[2]))" }
} else { Bad "no result line from OLD" }

# 4. what NEW received, then close pairing
$oldSha = Vm "hop-old" "bash /home/ubuntu/rehearsal/pair-old.sh sha"
$c = Vm "hop-new" "bash /home/ubuntu/rehearsal/pair-new-check.sh"
Write-Host $c
if ($c -match 'MODE (\d+)') { if ($Matches[1] -eq "600") { Ok "received report has mode 600" } else { Bad "received report mode is $($Matches[1])" } } else { Bad "NEW received no report" }
if ($c -match 'SHA ([0-9a-f]{64})') { if ($Matches[1] -eq $oldSha) { Ok "received report is identical to the one OLD sent" } else { Bad "report hashes differ" } }
if ($c -match 'STOPPED') { Ok "pairing was closed on NEW" } else { Bad "pairing is still running on NEW" }
$p = Vm "hop-old" "bash /home/ubuntu/rehearsal/pair-old.sh portcheck $newIp 8686"
if ($p -match 'PORT closed') { Ok "port 8686 on NEW is closed again" } else { Bad "port 8686 on NEW is still open" }
Vm "hop-old" "rm -f /home/ubuntu/code.txt" | Out-Null

# 5. evidence (refuses to print anything if a canary secret shows up, which would be a finding)
Write-Host "`n== Evidence"
foreach ($v in @(@("hop-new", "evidence-new.txt"), @("hop-old", "evidence-old.txt"))) {
  $r = Vm $v[0] "cd /home/ubuntu && sudo ./rehearsal/evidence.sh rehearsal-canaries.txt > $($v[1]); echo EXIT:`$?"
  if ($r -match 'EXIT:0') { & multipass transfer "$($v[0]):/home/ubuntu/$($v[1])" . ; Ok "$($v[1]) saved in this folder" }
  else { Bad "$($v[0]): evidence.sh refused or failed: $r" }
}

Write-Host ""
if ($fail -eq 0) { Write-Host "ALL PASS. Send me evidence-new.txt and evidence-old.txt." -ForegroundColor Green } else { Write-Host "There were FAIL lines: send me this whole output." -ForegroundColor Red }

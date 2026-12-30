# BaaRai/ARTEX start script (native Windows install) - ASCII only on purpose.
# Shares the portable PostgreSQL used by artex-ko (same server, different DB:
# artex_baarai). Runs alongside artex-ko (which uses 18787/18788) on its own
# ports 18790 (UI) / 18791 (traffic proxy). DSN comes from config.json.
#
# Windows native posture (no Docker runner, no Linux isolation):
#   ARTEX_ALLOW_UNISOLATED=1  - agent processes are not isolated from the server
#   ARTEX_SANDBOX=off         - tasks run locally on the host (no artex-runner)
# This matches how artex-ko ran. Do NOT use on a host holding real credentials.
$ErrorActionPreference = 'Stop'
$install = Split-Path -Parent $MyInvocation.MyCommand.Path
$pgbin   = 'C:\Users\Public\artex-ko-db\pg\bin'
$pgdata  = 'C:\Users\Public\artex-ko-db\pgdata'
$pglog   = 'C:\Users\Public\artex-ko-db\pg.log'

function Test-Port([int]$p) {
    try { $c = New-Object Net.Sockets.TcpClient; $c.Connect('127.0.0.1', $p); $c.Close(); return $true }
    catch { return $false }
}

# 1) PostgreSQL (shared with artex-ko)
if (Test-Port 5432) {
    Write-Host "[baarai] PostgreSQL already running"
} else {
    $pidf = Join-Path $pgdata 'postmaster.pid'
    if (Test-Path $pidf) {
        $sp = 0; [int]::TryParse((Get-Content $pidf -First 1 -ErrorAction SilentlyContinue), [ref]$sp) | Out-Null
        if ($sp -gt 0 -and -not (Get-Process -Id $sp -ErrorAction SilentlyContinue)) {
            Remove-Item $pidf -Force -ErrorAction SilentlyContinue
        }
    }
    Write-Host "[baarai] starting PostgreSQL ..."
    Start-Process -FilePath "$pgbin\pg_ctl.exe" `
        -ArgumentList '-D', "$pgdata", '-l', "$pglog", 'start' `
        -WindowStyle Hidden
    $ok = $false
    for ($i = 0; $i -lt 30; $i++) { if (Test-Port 5432) { $ok = $true; break }; Start-Sleep -Milliseconds 800 }
    if (-not $ok) { Write-Host "[baarai] ERROR: PostgreSQL did not start - see $pglog"; exit 1 }
    $ready = $false
    for ($i = 0; $i -lt 75; $i++) {
        $log = Get-Content $pglog -Raw -ErrorAction SilentlyContinue
        if ($log) {
            $s = $log.LastIndexOf("starting PostgreSQL")
            $r = $log.LastIndexOf("ready to accept connections")
            if ($s -ge 0 -and $r -gt $s) { $ready = $true; break }
        }
        Start-Sleep -Milliseconds 800
    }
    if (-not $ready) { Write-Host "[baarai] WARNING: PostgreSQL readiness not confirmed in log; continuing" }
    Write-Host "[baarai] PostgreSQL ready"
}

# 2) BaaRai/ARTEX backend (loopback only, ports 18790/18791)
if (Test-Port 18790) {
    Write-Host "[baarai] already running -> http://127.0.0.1:18790"
} else {
    # Native Windows posture
    $env:ARTEX_ALLOW_UNISOLATED = '1'
    $env:ARTEX_SANDBOX          = 'off'
    # Allow the LLM profile to point at local loopback endpoints:
    # 18799 = SIWC proxy (/v1/responses), 18797 = claude-bridge (Claude CLI).
    $env:ARTEX_LLM_PRIVATE_ENDPOINTS = '127.0.0.1:18799,127.0.0.1:18797'
    # New tasks start with the outbound target gate off, scoped or not.
    # Reviewing an agent-added target stays a per-task opt-in.
    $env:ARTEX_TARGET_GATE_DEFAULT = 'off'

    $started = $false
    for ($attempt = 1; $attempt -le 2 -and -not $started; $attempt++) {
        Write-Host "[baarai] starting BaaRai/ARTEX (attempt $attempt) ..."
        Start-Process -FilePath "$install\artex.exe" `
            -ArgumentList '-addr', '127.0.0.1:18790', '-proxy', '127.0.0.1:18791', '-exec-uid', '-1', '-exec-gid', '-1' `
            -WorkingDirectory $install `
            -RedirectStandardOutput "$install\baarai.out.log" `
            -RedirectStandardError  "$install\baarai.err.log" `
            -WindowStyle Hidden
        for ($i = 0; $i -lt 25; $i++) { if (Test-Port 18790) { $started = $true; break }; Start-Sleep -Milliseconds 800 }
        if (-not $started -and $attempt -lt 2) { Start-Sleep -Seconds 4 }
    }
    if ($started) { Write-Host "[baarai] open http://127.0.0.1:18790" }
    else { Write-Host "[baarai] ERROR: BaaRai did not start - see $install\baarai.err.log"; exit 1 }
}

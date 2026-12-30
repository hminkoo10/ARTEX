# Stop ONLY the BaaRai/ARTEX instance (port 18790) - leaves artex-ko (18787)
# and the shared PostgreSQL running. Both installs' exe is named artex.exe, so
# we target the PID that owns port 18790, never by process name.
$ErrorActionPreference = 'SilentlyContinue'
$conns = Get-NetTCPConnection -LocalPort 18790 -State Listen
if (-not $conns) {
    Write-Host "[baarai] not running on 18790"
    return
}
$pids = $conns | Select-Object -ExpandProperty OwningProcess -Unique
foreach ($procId in $pids) {
    $p = Get-Process -Id $procId -ErrorAction SilentlyContinue
    if ($p) {
        Write-Host "[baarai] stopping PID $procId ($($p.ProcessName))"
        Stop-Process -Id $procId -Force
    }
}
Write-Host "[baarai] stopped (artex-ko and PostgreSQL left running)"

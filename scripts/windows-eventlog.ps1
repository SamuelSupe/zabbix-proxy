#Requires -Version 5.1
#Requires -RunAsAdministrator
[CmdletBinding()]
param(
    [Parameter(Mandatory=$true)][string]$AgentExecutable,
    [Parameter(Mandatory=$true)][string]$ProxyAddress,
    [Parameter(Mandatory=$true)][string]$Hostname,
    [Parameter(Mandatory=$true)][string]$PskIdentity,
    [Parameter(Mandatory=$true)][string]$PskFile,
    [string]$OutputDirectory = (Join-Path $env:TEMP ('zabbix-proxy-' + [guid]::NewGuid().ToString('N')))
)
$ErrorActionPreference = 'Stop'
if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) { throw 'A real Windows host is required.' }
$AgentExecutable = (Resolve-Path $AgentExecutable).Path
$PskFile = (Resolve-Path $PskFile).Path
foreach ($value in @($ProxyAddress, $Hostname, $PskIdentity)) {
    if ($value.Contains("`n") -or $value.Contains("`r")) { throw 'Configuration values must be single-line.' }
}
if (Test-Path $OutputDirectory) { throw 'Choose a new output directory for this run.' }
New-Item -ItemType Directory -Path $OutputDirectory | Out-Null
$OutputDirectory = (Resolve-Path $OutputDirectory).Path
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
& icacls.exe $OutputDirectory /inheritance:r /grant:r "${sid}:(OI)(CI)F" '*S-1-5-18:(OI)(CI)F' | Out-Null
if ($LASTEXITCODE -ne 0) { throw 'Cannot restrict the test directory ACL.' }
$key = (Get-Content -Raw $PskFile).Trim()
if ($key -notmatch '^[0-9a-fA-F]{32,512}$' -or $key.Length % 2) { throw 'Invalid PSK file.' }
$privateKey = Join-Path $OutputDirectory 'agent.psk'
$source = 'ZabbixProxyAcceptance'
if (-not [Diagnostics.EventLog]::SourceExists($source)) { New-EventLog -LogName Application -Source $source }
if ([Diagnostics.EventLog]::LogNameFromSourceName($source, '.') -ne 'Application') { throw 'The test event source belongs to another log.' }
$runId = [guid]::NewGuid().ToString('N')
$itemKey = 'eventlog[Application,,,"^ZabbixProxyAcceptance$","^(1001|1002|1003)$",100,skip]'
$version = (& $AgentExecutable -V 2>&1 | Out-String).Trim()
if ($LASTEXITCODE -ne 0) { throw 'Cannot run the supplied Agent binary.' }
$agent2 = [IO.Path]::GetFileName($AgentExecutable) -match 'agent2'
$listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
$listener.Start(); $port = $listener.LocalEndpoint.Port; $listener.Stop()
$log = Join-Path $OutputDirectory 'agent.log'
$config = Join-Path $OutputDirectory 'agent.conf'
$lines = @("Hostname=$Hostname", "ServerActive=$ProxyAddress", 'Server=127.0.0.1', 'ListenIP=127.0.0.1',
    "ListenPort=$port", 'LogType=file', "LogFile=$log", 'LogFileSize=0', 'DebugLevel=4',
    'RefreshActiveChecks=60', 'BufferSend=1', 'Timeout=10', 'TLSConnect=psk', 'TLSAccept=psk',
    "TLSPSKIdentity=$PskIdentity", "TLSPSKFile=$privateKey")
if (-not $agent2) { $lines += 'StartAgents=0' }
$process = $null
try {
    Set-Content -Encoding Ascii -Path $privateKey -Value $key
    $key = $null
    [IO.File]::WriteAllLines($config, $lines, [Text.UTF8Encoding]::new($false))
    $process = Start-Process -FilePath $AgentExecutable -ArgumentList @('-f', '-c', ('"' + $config + '"')) -PassThru
    Start-Sleep -Seconds 15
    if ($process.HasExited) { throw "Agent exited; inspect $log" }
    $events = @()
    foreach ($case in @(@(1001,'Information',1), @(1002,'Warning',2), @(1003,'Error',4))) {
        $message = "ZABBIX-PROXY-$runId-$($case[0])"
        Write-EventLog -LogName Application -Source $source -EventId $case[0] -EntryType $case[1] -Message $message
        $record = Get-WinEvent -FilterHashtable @{LogName='Application';ProviderName=$source;Id=$case[0]} -MaxEvents 1
        $events += @{message=$message;event_id=$case[0];severity=$case[2];source=$source;record_id=$record.RecordId;
            timestamp=([DateTimeOffset]($record.TimeCreated.ToUniversalTime())).ToUnixTimeSeconds()}
    }
    $manifest = @{producer_state='events_written';run_id=$runId;host=$Hostname;item_key=$itemKey;events=$events;
        windows=[Environment]::OSVersion.VersionString;agent_version=$version;
        agent_sha256=(Get-FileHash -Algorithm SHA256 $AgentExecutable).Hash.ToLowerInvariant()}
    $manifest | ConvertTo-Json -Depth 8 | Set-Content -Encoding UTF8 (Join-Path $OutputDirectory 'manifest.json')
    Start-Sleep -Seconds 30
    if ($process.HasExited) { throw "Agent exited; inspect $log" }
    Write-Output "Producer artifacts: $OutputDirectory"
    Write-Output 'Run verify-windows-events.py against actual mock DataWay receipts to establish delivery.'
}
finally {
    if ($null -ne $process -and -not $process.HasExited) { Stop-Process -Id $process.Id; $process.WaitForExit() }
    Remove-Item -ErrorAction SilentlyContinue $privateKey
}

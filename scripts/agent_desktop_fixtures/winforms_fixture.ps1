# Test-only WinForms window for scripts/agent_desktop_validate.py (Windows).
# Exposes the same controls and state file as gtk_fixture.py:
#   TextBox "Text target" -> state.text; Button "Click target" -> state.clicks;
#   ListBox "Scroll target" (100 rows) -> state.scroll (index of the top visible row, polled).
# Environment: XMESH_AD_TITLE (window title), XMESH_AD_STATE (state JSON path, written atomically).

Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing

$title = if ($env:XMESH_AD_TITLE) { $env:XMESH_AD_TITLE } else { 'xmesh-ad-winforms' }
$statePath = $env:XMESH_AD_STATE
$state = [ordered]@{ clicks = 0; text = ''; scroll = 0 }

function Write-State {
    if (-not $statePath) { return }
    $tmp = "$statePath.tmp"
    # UTF-8 without a BOM: the harness reads the state with Python's json module.
    [System.IO.File]::WriteAllText($tmp, ($state | ConvertTo-Json -Compress), (New-Object System.Text.UTF8Encoding($false)))
    Move-Item -LiteralPath $tmp -Destination $statePath -Force
}

$form = New-Object System.Windows.Forms.Form
$form.Text = $title
$form.ClientSize = New-Object System.Drawing.Size(640, 480)
$form.StartPosition = 'Manual'
$form.Location = New-Object System.Drawing.Point(480, 260)

$textBox = New-Object System.Windows.Forms.TextBox
$textBox.AccessibleName = 'Text target'
$textBox.Location = New-Object System.Drawing.Point(12, 12)
$textBox.Size = New-Object System.Drawing.Size(300, 24)
$textBox.Add_TextChanged({ $state.text = $textBox.Text; Write-State })
$form.Controls.Add($textBox)

$button = New-Object System.Windows.Forms.Button
$button.AccessibleName = 'Click target'
$button.Text = 'Click target'
$button.Location = New-Object System.Drawing.Point(330, 10)
$button.Size = New-Object System.Drawing.Size(140, 28)
$button.Add_Click({ $state.clicks += 1; Write-State })
$form.Controls.Add($button)

# A ListBox takes the wheel and focus (a Panel does not), so the harness can hover and focus it.
$list = New-Object System.Windows.Forms.ListBox
$list.AccessibleName = 'Scroll target'
$list.IntegralHeight = $false
$list.Location = New-Object System.Drawing.Point(12, 52)
$list.Size = New-Object System.Drawing.Size(600, 400)
for ($i = 0; $i -lt 100; $i++) { [void]$list.Items.Add(('row-{0:D3}' -f $i)) }
$list.Add_MouseEnter({ $list.Focus() | Out-Null })
$form.Controls.Add($list)
$form.Add_Shown({ $list.Focus() | Out-Null })

# Poll the top visible row so the state file always holds the current scroll position.
$timer = New-Object System.Windows.Forms.Timer
$timer.Interval = 100
$timer.Add_Tick({
    $offset = [int]$list.TopIndex
    if ($offset -ne $state.scroll) { $state.scroll = $offset; Write-State }
})
$timer.Start()

Write-State
[System.Windows.Forms.Application]::Run($form)

# Draws winbeam.ico (a monitor with an arrow).
Add-Type -AssemblyName System.Drawing
$png = foreach ($n in 16,24,32,48,256) {
  $b = New-Object Drawing.Bitmap $n,$n; $g = [Drawing.Graphics]::FromImage($b); $g.SmoothingMode='AntiAlias'; $k=$n/32.0; $g.ScaleTransform($k,$k)
  $g.FillRectangle((New-Object Drawing.SolidBrush ([Drawing.Color]::FromArgb(47,111,214))),1,4,30,20)
  $w = [Drawing.Brushes]::White
  $g.FillRectangle($w,4,7,24,14)
  $p = New-Object Drawing.SolidBrush ([Drawing.Color]::FromArgb(47,111,214))
  $g.FillPolygon($p,[Drawing.PointF[]]@((New-Object Drawing.PointF 13,9),(New-Object Drawing.PointF 21,14),(New-Object Drawing.PointF 13,19)))
  $g.FillRectangle($p,13,24,6,3); $g.FillRectangle($p,9,27,14,2); $g.Dispose()
  $m = New-Object IO.MemoryStream; $b.Save($m,[Drawing.Imaging.ImageFormat]::Png); ,@($n,$m.ToArray())
}
$o = New-Object IO.MemoryStream; $w = New-Object IO.BinaryWriter $o
$w.Write([uint16]0); $w.Write([uint16]1); $w.Write([uint16]$png.Count); $off = 6 + 16*$png.Count
foreach ($i in $png) { $s=[byte]($i[0] % 256); $w.Write($s); $w.Write($s); $w.Write([uint16]0); $w.Write([uint16]1); $w.Write([uint16]32); $w.Write([uint32]$i[1].Length); $w.Write([uint32]$off); $off += $i[1].Length }
foreach ($i in $png) { $w.Write([byte[]]$i[1]) }
[IO.File]::WriteAllBytes("$PSScriptRoot\winbeam.ico", $o.ToArray())

using System.Windows;
using System.Windows.Automation;
using System.Windows.Automation.Peers;
using System.Windows.Documents;
using System.Windows.Input;
using System.Windows.Media;

namespace WinBeam;

/// A line chart of the last minute. Hovering shows the values at that moment on
/// all charts at once.
public sealed class Chart : FrameworkElement
{
    private const int Points = 61;
    private const double Header = 44, Axis = 34, Plot = 112, Bottom = 6;
    private static int? _hover; // seconds ago
    private static event Action? HoverChanged;

    public static readonly DependencyProperty TitleProperty = Register(nameof(Title));
    public static readonly DependencyProperty UnitProperty = Register(nameof(Unit));

    private static DependencyProperty Register(string name) => DependencyProperty.Register(name, typeof(string), typeof(Chart),
        new FrameworkPropertyMetadata("", FrameworkPropertyMetadataOptions.AffectsRender));

    private readonly List<double> _data = [];
    private string _note = "";

    public string Title { get => (string)GetValue(TitleProperty); set => SetValue(TitleProperty, value); }
    public string Unit { get => (string)GetValue(UnitProperty); set => SetValue(UnitProperty, value); }
    public double FixedScale { get; set; }
    public double SmallestScale { get; set; } = 1;

    public Chart()
    {
        Height = Header + Plot + Bottom;
        SnapsToDevicePixels = true;
        HoverChanged += InvalidateVisual;
        Unloaded += (_, _) => HoverChanged -= InvalidateVisual;
    }

    public void Add(double value, string note)
    {
        _data.Add(value);
        if (_data.Count > Points) _data.RemoveAt(0);
        _note = note;
        AutomationProperties.SetName(this, Loc.T("chart.summary", Title, Label(value), note, Label(Highest())));
        InvalidateVisual();
    }

    /// Lets screen readers find the chart and read its summary.
    protected override AutomationPeer OnCreateAutomationPeer() => new Peer(this);

    private sealed class Peer(Chart c) : FrameworkElementAutomationPeer(c)
    {
        protected override AutomationControlType GetAutomationControlTypeCore() => AutomationControlType.Image;
        protected override string GetClassNameCore() => nameof(Chart);
    }

    private double Highest() => _data.Where(d => !double.IsNaN(d)).DefaultIfEmpty(double.NaN).Max();

    private string Label(double v) => double.IsNaN(v) ? "–" : v.ToString(Unit == "%" || v >= 100 ? "0" : "0.0", Loc.Instance.Culture) + Unit;

    /// Rounds the top of the axis up to 1, 2 or 5 times a power of ten.
    private static double Nice(double v)
    {
        var p = Math.Pow(10, Math.Floor(Math.Log10(v)));
        return v <= p ? p : v <= 2 * p ? 2 * p : v <= 5 * p ? 5 * p : 10 * p;
    }

    protected override void OnMouseMove(MouseEventArgs e)
    {
        var x = e.GetPosition(this).X;
        Hover(x < Axis ? null : (int)Math.Round((ActualWidth - 6 - x) / Step));
    }

    protected override void OnMouseLeave(MouseEventArgs e) => Hover(null);

    private static void Hover(int? n)
    {
        if (n is < 0) n = 0;
        if (n == _hover) return;
        _hover = n;
        HoverChanged?.Invoke();
    }

    private double Step => (ActualWidth - Axis - 6) / (Points - 1);

    protected override void OnRender(DrawingContext dc)
    {
        // The inherited text colour tells whether the theme is dark.
        var ink = TextElement.GetForeground(this) as SolidColorBrush ?? Brushes.Black;
        var dark = ink.Color.R > 128;
        SolidColorBrush B(string light, string darkHex) => new((Color)ColorConverter.ConvertFromString(dark ? darkHex : light));
        var series = B("#257de0", "#338ced");
        var surface = B("#ffffff", "#191919");
        var muted = B("#666666", "#9c9c9c");
        var grid = new Pen(B("#e7e7e7", "#303030"), 1);
        var baseline = new Pen(B("#c2c2c2", "#474747"), 1);

        dc.DrawRectangle(Brushes.Transparent, null, new Rect(0, 0, ActualWidth, ActualHeight)); // catches the mouse

        var at = _hover is { } n ? _data.Count - 1 - n : -1;
        var hovering = at >= 0 && at < _data.Count;

        dc.DrawText(Text(Title, 13, ink, FontWeights.SemiBold), new Point(0, 0));
        dc.DrawText(Text(_note, 12, muted), new Point(0, 19));
        var number = Text(Label(hovering ? _data[at] : _data.Count > 0 ? _data[^1] : double.NaN), 20, ink, FontWeights.SemiBold);
        dc.DrawText(number, new Point(ActualWidth - number.Width, -3));
        if (hovering && _hover > 0)
        {
            var ago = Text(Loc.T("chart.ago", _hover), 12, muted);
            dc.DrawText(ago, new Point(ActualWidth - number.Width - ago.Width - 8, 4));
        }

        double bottom = Header + Plot, right = ActualWidth - 6, highest = Highest();
        var max = FixedScale > 0 ? FixedScale : Nice(Math.Max(SmallestScale, double.IsNaN(highest) ? 0 : highest));
        foreach (var u in new[] { 0, 0.5, 1 })
        {
            var y = Math.Round(bottom - u * Plot) + 0.5;
            dc.DrawLine(u == 0 ? baseline : grid, new Point(Axis, y), new Point(ActualWidth, y));
            var t = Text((u * max).ToString("0.#", Loc.Instance.Culture), 11, muted);
            dc.DrawText(t, new Point(Axis - 8 - t.Width, y - t.Height / 2));
        }

        Point P(int i) => new(right - (_data.Count - 1 - i) * Step, bottom - Math.Clamp(_data[i] / max, 0, 1) * Plot);
        var wash = new SolidColorBrush(series.Color) { Opacity = 0.10 };
        var stroke = new Pen(series, 2) { LineJoin = PenLineJoin.Round, StartLineCap = PenLineCap.Round, EndLineCap = PenLineCap.Round };
        for (var i = 0; i < _data.Count; i++) // one shape per unbroken run; a gap means no data
        {
            if (double.IsNaN(_data[i])) continue;
            var from = i;
            while (i + 1 < _data.Count && !double.IsNaN(_data[i + 1])) i++;
            var points = Enumerable.Range(from, i - from + 1).Select(P).ToList();
            StreamGeometry area = new(), line = new();
            using (var g = area.Open())
            {
                g.BeginFigure(new Point(points[0].X, bottom), true, true);
                g.PolyLineTo(points, false, false);
                g.LineTo(new Point(points[^1].X, bottom), false, false);
            }
            using (var g = line.Open())
            {
                g.BeginFigure(points[0], false, false);
                g.PolyLineTo(points.Skip(1).ToList(), true, true);
            }
            dc.DrawGeometry(wash, null, area);
            dc.DrawGeometry(null, stroke, line);
        }

        if (hovering)
        {
            var x = Math.Round(P(at).X) + 0.5;
            dc.DrawLine(new Pen(muted, 1), new Point(x, Header), new Point(x, bottom));
        }
        var dot = hovering ? at : _data.Count - 1;
        if (dot >= 0 && !double.IsNaN(_data[dot])) dc.DrawEllipse(series, new Pen(surface, 2), P(dot), 5, 5);
    }

    private FormattedText Text(string s, double size, Brush brush, FontWeight? weight = null) =>
        new(s, Loc.Instance.Culture, FlowDirection.LeftToRight, new Typeface(TextElement.GetFontFamily(this), FontStyles.Normal, weight ?? FontWeights.Normal, FontStretches.Normal),
            size, brush, VisualTreeHelper.GetDpi(this).PixelsPerDip);
}

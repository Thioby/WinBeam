using System.Security.Cryptography;
using System.Windows;
using System.Windows.Controls;
using System.Windows.Media;
using System.Windows.Threading;

namespace WinBeam;

public partial class MainWindow : Window
{
    private readonly DispatcherTimer _timer = new() { Interval = TimeSpan.FromSeconds(2) };
    private readonly SemaphoreSlim _queue = new(1);
    private readonly Meter _meter = new();
    private bool _filling = true; // the program is changing the fields, not a person
    private int _busy;            // commands in progress
    private int _change;          // number of the latest change; status read before it is stale
    private Status _status = new();

    public MainWindow()
    {
        InitializeComponent();
        MaxHeight = SystemParameters.WorkArea.Height;
        FillLanguages();
        _filling = false;
        _timer.Tick += async (_, _) => await Refresh();
        Loaded += async (_, _) => { await Refresh(); _timer.Start(); _ = Measure(); };
    }

    private async Task Refresh()
    {
        if (_busy > 0) return;
        var change = _change;
        try
        {
            var s = await Engine.GetStatus();
            if (_busy == 0 && change == _change) Show(s);
        }
        catch (Exception e) { Say(e.Message, true); }
    }

    private void Show(Status s)
    {
        _filling = true;
        _status = s;
        _meter.Gpus = s.Gpus;
        StateText.Text = Loc.T(!s.Installed ? "app.not_installed" : s.Running ? "app.running" : "app.stopped");
        Lamp.Fill = new SolidColorBrush(!s.Running ? Color.FromRgb(0x8A, 0x8F, 0x94) : s.Home ? Color.FromRgb(0x2E, 0xA0, 0x5A) : Color.FromRgb(0xE0, 0x8A, 0x1E));
        StateNote.Text = !s.Installed ? Loc.T("app.desc.not_installed")
            : !s.Running ? Loc.T("app.desc.stopped")
            : !s.Home ? Loc.T("app.desc.untrusted")
            : s.Viewers.Length == 0 ? Loc.T("app.desc.waiting")
            : Loc.T("app.desc.watching", string.Join(", ", s.Viewers.Select(v => v.Address).Distinct())) + "\n" + Describe(s.Stream);
        InstallButton.Visibility = s.Installed ? Visibility.Collapsed : Visibility.Visible;
        StartButton.Visibility = StopButton.Visibility = s.Installed ? Visibility.Visible : Visibility.Collapsed;
        StartButton.IsEnabled = !s.Running;
        StopButton.IsEnabled = s.Running;
        TrustButton.Visibility = s.Running && !s.Home ? Visibility.Visible : Visibility.Collapsed;
        Address.Text = s.Urls.FirstOrDefault() ?? Loc.T("app.no_network");
        CopyButton.IsEnabled = s.Urls.Length > 0;
        Autostart.IsChecked = s.Autostart;
        Autostart.IsEnabled = s.Installed;

        foreach (var r in new[] { LoginWindows, LoginPassword, LoginBoth }) { r.IsChecked = (string)r.Tag == s.Login; r.IsEnabled = s.Installed; }
        PasswordPanel.Visibility = s.Login != "windows" ? Visibility.Visible : Visibility.Collapsed;
        WindowsPanel.Visibility = s.Login != "password" ? Visibility.Visible : Visibility.Collapsed;
        PasswordPanel.IsEnabled = s.Installed;
        CheckLabel.Text = Loc.T("login.check_label", s.User);

        var lists = new[] { Profile, Fps, Mbps, Resolution, Encoder };
        foreach (var c in lists) c.IsEnabled = s.Installed;
        if (!lists.Any(c => c.IsDropDownOpen)) // leave a list alone while it is open
        {
            Select(Fps, s.Fps.ToString());
            Select(Mbps, s.Mbps.ToString());
            Select(Resolution, s.Height.ToString());
            Select(Encoder, s.Encoder);
            SelectProfile();
        }
        _filling = false;
    }

    private static string Describe(StreamInfo? i) => i == null ? "" : Loc.T("app.stream", i.W, i.H, i.Fps, i.Mbps,
        i.Encoder switch { "nvidia" => "NVIDIA NVENC", "intel" => "Intel Quick Sync", _ => Loc.T("perf.encoder.cpu") });

    /// Adds a point to every chart once a second.
    private async Task Measure()
    {
        using var timer = new PeriodicTimer(TimeSpan.FromSeconds(1));
        while (await timer.WaitForNextTickAsync())
        {
            var m = await Task.Run(_meter.Read);
            var a = _status.Running ? Engine.ReadState() : null;
            var watched = a is { Viewers.Length: > 0 };
            CpuChart.Add(m.Cpu, Loc.T("chart.cpu.note"));
            GpuChart.Add(m.Gpu, m.GpuNote.Length > 0 ? m.GpuNote : Loc.T("chart.no_data"));
            var note = m.LinkSpeed > 0 ? Loc.T("chart.network.note", Math.Round(100 * m.Network / m.LinkSpeed, 1), Math.Round(m.LinkSpeed)) : Loc.T("app.no_network");
            NetworkChart.Add(m.Network, watched ? note + ", " + Loc.T("chart.network.stream", a!.Sending) : note);
            PingChart.Add(watched && a!.Ping >= 0 ? a.Ping : double.NaN, watched ? Loc.T("chart.ping.note", a!.Loss) : Loc.T("chart.ping.idle"));
        }
    }

    private static void Select(ComboBox c, string tag)
    {
        var item = c.Items.Cast<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == tag);
        if (item == null) c.Items.Add(item = new ComboBoxItem { Content = tag, Tag = tag }); // set from the command line
        c.SelectedItem = item;
    }

    private static string Value(ComboBox c) => (string?)((ComboBoxItem?)c.SelectedItem)?.Tag ?? "";

    private void SelectProfile()
    {
        var tag = $"{Value(Fps)};{Value(Mbps)};{Value(Resolution)}";
        Select(Profile, Profile.Items.Cast<ComboBoxItem>().Any(i => (string)i.Tag == tag) ? tag : "");
    }

    private void Say(string text, bool error = false)
    {
        Message.Text = text;
        if (error) Message.Foreground = new SolidColorBrush(Color.FromRgb(0xE0, 0x5A, 0x4A));
        else Message.ClearValue(ForegroundProperty);
    }

    /// Runs commands one after another and shows the result. Longer ones block the window.
    private async Task<bool> Do(Func<Task> what, string during, string done, bool block = true)
    {
        _busy++;
        _change++;
        if (block) Controls.IsEnabled = false;
        Say(Loc.T(during));
        var ok = false;
        await _queue.WaitAsync();
        try { await what(); Say(Loc.Has(done) ? Loc.T(done) : done); ok = true; }
        catch (Exception e) { Say(e.Message, true); }
        finally { _queue.Release(); }
        if (block) Controls.IsEnabled = true;
        _busy--;
        await Refresh();
        return ok;
    }

    private async void Install_Click(object s, RoutedEventArgs e)
    {
        string? password = null;
        if (await Do(async () => password = await Engine.Install(), "app.installing", "app.updated") && password != null)
        {
            NewPassword.Text = password;
            Say(Loc.T("app.installed"));
        }
    }

    private async void Start_Click(object s, RoutedEventArgs e) => await Do(Engine.Start, "app.starting", "app.started");

    private async void Stop_Click(object s, RoutedEventArgs e) =>
        await Do(Engine.Stop, "app.stopping", Autostart.IsChecked == true ? "app.stopped_until_restart" : "app.stopped_now");

    private async void Autostart_Click(object s, RoutedEventArgs e)
    {
        var on = Autostart.IsChecked == true;
        await Do(() => Engine.Set(new { Autostart = on }), "app.saving", on ? "app.autostart_on" : "app.autostart_off", block: false);
    }

    private async void Trust_Click(object s, RoutedEventArgs e) => await Do(Engine.TrustNetwork, "app.trusting", "app.trusted");

    private void Copy_Click(object s, RoutedEventArgs e)
    {
        try { Clipboard.SetText(Address.Text); Say(Loc.T("app.copied")); }
        catch (System.Runtime.InteropServices.ExternalException) { Say(Loc.T("app.clipboard_busy"), true); }
    }

    private async void Login_Click(object s, RoutedEventArgs e)
    {
        if (_filling) return;
        var login = (string)((RadioButton)s).Tag;
        await Do(() => Engine.Set(new { Login = login }), "app.saving", "app.saved", block: false);
    }

    private void NewPassword_Changed(object s, TextChangedEventArgs e) => SetPasswordButton.IsEnabled = NewPassword.Text.Trim().Length >= 10;

    private void Generate_Click(object s, RoutedEventArgs e)
    {
        const string abc = "abcdefghjkmnpqrstuvwxyz23456789";
        NewPassword.Text = string.Join("-", Enumerable.Range(0, 4).Select(_ => RandomNumberGenerator.GetString(abc, 4)));
        Say(Loc.T("login.generated"));
    }

    private async void SetPassword_Click(object s, RoutedEventArgs e)
    {
        var password = NewPassword.Text.Trim(); // the sign-in page trims it too
        if (await Do(() => Engine.Set(new { Password = password }), "login.setting", "login.password_set")) NewPassword.Clear();
    }

    private async void Check_Click(object s, RoutedEventArgs e)
    {
        var password = WindowsPassword.Password;
        WindowsPassword.Clear();
        await Do(() => Engine.CheckLogin(_status.User, password), "login.checking", Loc.T("login.check_ok", _status.User));
    }

    private void Profile_Changed(object s, SelectionChangedEventArgs e)
    {
        var p = Value(Profile).Split(';');
        if (_filling || p.Length != 3) return;
        _filling = true;
        Select(Fps, p[0]); Select(Mbps, p[1]); Select(Resolution, p[2]);
        _filling = false;
        SavePerformance();
    }

    private void Performance_Changed(object s, SelectionChangedEventArgs e)
    {
        if (!_filling) SavePerformance();
    }

    private async void SavePerformance()
    {
        _filling = true;
        SelectProfile();
        _filling = false;
        var p = new { Fps = int.Parse(Value(Fps)), Mbps = int.Parse(Value(Mbps)), Height = int.Parse(Value(Resolution)), Encoder = Value(Encoder) };
        await Do(() => Engine.Set(p), "app.saving", "app.saved", block: false);
    }

    private void FillLanguages()
    {
        LanguageList.Items.Clear();
        LanguageList.Items.Add(new ComboBoxItem { Content = Loc.T("language.system"), Tag = "" });
        foreach (var (code, name) in Loc.Languages) LanguageList.Items.Add(new ComboBoxItem { Content = name, Tag = code });
        Select(LanguageList, Loc.Languages.Any(l => l.Code == Loc.Instance.Choice) ? Loc.Instance.Choice : "");
    }

    private void Language_Changed(object s, SelectionChangedEventArgs e)
    {
        if (_filling || LanguageList.SelectedItem == null) return;
        Loc.Instance.Choose(Value(LanguageList));
        ((ComboBoxItem)LanguageList.Items[0]).Content = Loc.T("language.system");
        Say("");
        Show(_status);
    }
}

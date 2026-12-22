using System.ComponentModel;
using System.Globalization;
using System.IO;
using System.Reflection;
using System.Text.Json;
using System.Windows.Data;
using System.Windows.Markup;

namespace WinBeam;

/// Texts from locales/*.json, shared with the web page. A new file there is a
/// new language. English fills any gaps in a translation.
public sealed class Loc : INotifyPropertyChanged
{
    private static readonly string File_ = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "WinBeam", "language.txt");
    private static readonly CultureInfo System_ = CultureInfo.CurrentUICulture;
    private static readonly Dictionary<string, Dictionary<string, string>> All = Load();
    public static Loc Instance { get; } = new(); // after the fields above, which it needs

    private Dictionary<string, string> _text = All["en"];

    public event PropertyChangedEventHandler? PropertyChanged;

    public string this[string key] => _text.GetValueOrDefault(key) ?? All["en"].GetValueOrDefault(key) ?? key;

    /// The language someone picked, or "" to follow Windows.
    public string Choice { get; private set; } = "";
    public CultureInfo Culture { get; private set; } = CultureInfo.InvariantCulture;
    public static IEnumerable<(string Code, string Name)> Languages => All.Select(l => (l.Key, l.Value["language.name"])).OrderBy(l => l.Item2);

    private Loc()
    {
        try { Choice = File.ReadAllText(File_).Trim(); } catch (IOException) { }
        Apply();
    }

    public static string T(string key, params object[] args) =>
        args.Length == 0 ? Instance[key] : string.Format(Instance.Culture, Instance[key], args);

    public static bool Has(string key) => All["en"].ContainsKey(key);

    public void Choose(string code)
    {
        Choice = code;
        try
        {
            Directory.CreateDirectory(Path.GetDirectoryName(File_)!);
            File.WriteAllText(File_, code);
        }
        catch (IOException) { } // the choice then lasts until the window closes
        Apply();
        PropertyChanged?.Invoke(this, new PropertyChangedEventArgs(Binding.IndexerName));
    }

    private void Apply()
    {
        var code = All.ContainsKey(Choice) ? Choice : All.ContainsKey(System_.TwoLetterISOLanguageName) ? System_.TwoLetterISOLanguageName : "en";
        _text = All[code];
        Culture = CultureInfo.GetCultureInfo(code);
    }

    private static Dictionary<string, Dictionary<string, string>> Load()
    {
        var a = Assembly.GetExecutingAssembly();
        return a.GetManifestResourceNames().Where(n => n.StartsWith("locales/")).ToDictionary(n => n["locales/".Length..], n =>
        {
            using var s = a.GetManifestResourceStream(n)!;
            return JsonSerializer.Deserialize<Dictionary<string, string>>(s)!;
        });
    }
}

/// XAML markup for a text in the chosen language. Follows language changes.
public sealed class T(string key) : MarkupExtension
{
    public object? Arg { get; set; }

    public override object ProvideValue(IServiceProvider services)
    {
        var b = new Binding($"[{key}]") { Source = Loc.Instance, Mode = BindingMode.OneWay };
        if (Arg != null) { b.Converter = Format.Instance; b.ConverterParameter = Arg; }
        return b.ProvideValue(services);
    }

    private sealed class Format : IValueConverter
    {
        public static readonly Format Instance = new();
        public object Convert(object value, Type type, object arg, CultureInfo culture) => string.Format((string)value, arg);
        public object ConvertBack(object value, Type type, object arg, CultureInfo culture) => throw new NotSupportedException();
    }
}

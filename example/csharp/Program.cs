// Тот же state store, что и в Go-примере, — но из C#.
// Приложение не знает ни про YDB, ни про язык, на котором написан компонент.
using Dapr.Client;

var client = new DaprClientBuilder().Build();

var greeting = await client.GetStateAsync<Greeting>("ydb-state", "shared:greeting");
if (greeting is null)
{
    Console.WriteLine("shared:greeting не найден — сначала запустите Go-пример.");
    return;
}
Console.WriteLine($"Прочитано из state store: [{greeting.Lang}] {greeting.Message}");

await client.SaveStateAsync("ydb-state", "shared:reply",
    new Greeting("csharp", "Привет из C#! Компонент тот же."));
Console.WriteLine("Записан shared:reply — тот же компонент, другой язык.");

record Greeting(string Lang, string Message);

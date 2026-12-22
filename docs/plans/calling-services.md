# Plan: calling other services

Status: built on 2026-12-22, on macOS. How to use it is in the [runtime reference](../runtime.md#calling-other-services).

## What changed from the first version of this plan

- **Any answer is `received`,** with its code and body. `no_reply` means there was no answer. The app decides what a 404 means.
- **Reading JSON is separate,** in `std.json`. An app can import it for several records, so it can call services with different replies.
- **Headers are a third function,** `http_send`, which also takes the method.
- **The value function is `url_encode`,** the name browser code already uses.
- **Reading JSON returns an optional record.** The first build returned a list with one record or none, because optional values came later ([plan](lists-and-optionals.md)).

## Not done

- Whole numbers over 2,147,483,647, which some services use as IDs.
- Reading reply headers, sending files, and streaming.
- Your own server functions still run one after another in a server-side `together` block.

# The first version

## Goal

Server code can call another service in plain, typed code. A slow or broken service becomes an ordinary result to handle, never a hung or crashed request.

```flint
import std.http[Forecast]

server fn forecast(city: String) -> ForecastResult {
  match http_get("https://weather.example/today?city=" + url_text(city)) {
    fetched(forecast) { ready(forecast) }
    failed(problem) { unavailable("The weather service isn't answering.") }
  }
}
```

Today a server function can only wait on storage. This is the largest gap between Flint and other languages for async work.

## What it adds

| Name | What it does |
| --- | --- |
| `http_get(url)` | Gets JSON and checks it against the imported type |
| `http_post(url, body)` | Sends text and reads a JSON reply the same way |
| `url_text(value)` | Makes a value safe to put in an address |
| `secret(name)` | Reads a key from the server's environment. The compiler refuses it in browser code |
| `wait_ms(ms)` | Waits without using the processor |

Every request returns a choice: `fetched` with the typed value, or `failed` with a reason (`timeout`, `refused`, `status`, `not_json`, `wrong_shape`) and the HTTP status if there was one.

## Rules

- **Waiting is free:** a waiting call gives up its execution slot, as storage calls do now, so thousands can wait at once.
- **Time limit:** a request to a service stops after 3 seconds, or sooner if the call's own 5 seconds are nearly up. That leaves time to answer the user.
- **Size limit:** replies over 1 MB fail.
- **Private addresses are refused:** an address typed by a user must not reach the server's own network. The check happens after the name is looked up, on every connection, including redirects. `FLINT_HTTP_ALLOW` lists private hosts an app may use.
- **Secrets stay put:** keys never go to a different host after a redirect, and never appear in logs or error messages.

## Several at once

`together` in server code runs its calls one after another today. Requests to services should overlap:

```flint
together {
  let weather = http_get(weather_url)
  let traffic = http_get(traffic_url)
}
```

The compiled code starts every request in the block, then waits for each reply. It needs no threads and no extra copies of the call. Two 200 ms requests then take about 200 ms, not 400.

## Steps

1. **`wait_ms`, `url_text` and `secret`.** They prove the way a library adds server functions with no storage.
2. **`http_get` and `http_post`** with the limits above. Tests use a local service that is slow, broken, oversized, redirecting, or private.
3. **Overlapping requests in `together`.**
4. **Compare** with Go, Node, and Elixir: 1,000 clients whose calls each wait on a 50 ms service.
5. **An example app and docs.**

An independent review comes straight after step 2, because it handles secrets and outside addresses.

## Open questions

- **Several reply types.** `import std.http[Forecast]` allows one type per app, like storage does. Calling two services with different replies needs more. Generic functions would solve this properly, for storage too.
- **Headers.** Most services need an `Authorization` header. The likely form is a third argument, but it should be settled with real services in step 2.

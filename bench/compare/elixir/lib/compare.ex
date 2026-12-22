defmodule Compare do
  # The Elixir version of app/server.fl, on Bandit and Plug as Phoenix uses them.
  use Application

  def start(_type, _args) do
    port = String.to_integer(System.fetch_env!("PORT"))
    server = {Bandit, plug: Compare.Router, ip: {127, 0, 0, 1}, port: port, startup_log: false}
    # Finch keeps 50 connections to a service unless told otherwise.
    client = {Finch, name: Compare.Finch, pools: %{default: [size: 1024]}}
    Supervisor.start_link([client, server], strategy: :one_for_one)
  end
end

defmodule Compare.Router do
  @behaviour Plug
  import Plug.Conn

  defguardp is_int(value) when is_integer(value) and value >= -2_147_483_648 and value <= 2_147_483_647

  def init(options), do: options

  def call(%{method: "POST", path_info: ["rpc", name]} = conn, _options) do
    with {:ok, body, conn} <- read_body(conn, length: 16_384),
         {:ok, [argument]} <- JSON.decode(body),
         {:ok, result} <- run(name, argument) do
      conn
      |> put_resp_content_type("application/json")
      |> send_resp(200, JSON.encode_to_iodata!(result))
    else
      _ -> send_resp(conn, 422, "Send one argument.")
    end
  end

  def call(conn, _options), do: send_resp(conn, 404, "Not found.")

  defp run("request", %{"x" => x, "y" => y}) when is_int(x) and is_int(y) do
    {:ok, if(x < 0, do: %{case: "stop", value: true}, else: %{case: "move", value: %{x: wrap(x + 1), y: y}})}
  end

  defp run("records", rounds) when is_int(rounds), do: {:ok, records(0, rounds, 0)}
  defp run("walk", rounds) when is_int(rounds), do: {:ok, walk(rounds)}
  defp run("words", rounds) when is_int(rounds), do: {:ok, words(0, rounds, 0)}

  defp run("wait", ms) when is_int(ms) and ms >= 0 do
    Process.sleep(ms)
    {:ok, true}
  end

  defp run("fetch", id) when is_int(id), do: {:ok, item_name(id)}

  defp run("fetch_two", id) when is_int(id) do
    names = [Task.async(fn -> item_name(id) end), Task.async(fn -> item_name(id) end)] |> Task.await_many()
    {:ok, Enum.join(names, " ")}
  end

  defp run(_name, _argument), do: :error

  defp item_name(id) do
    request = Finch.build(:get, System.fetch_env!("SERVICE") <> "?id=" <> Integer.to_string(id))
    {:ok, %{body: body}} = Finch.request(request, Compare.Finch, receive_timeout: 3000)
    %{"name" => name} = JSON.decode!(body)
    name
  end

  defp records(i, rounds, total) when i >= rounds, do: total

  defp records(i, rounds, total) do
    {:move, point} = {:move, %{x: i, y: 2}}
    total = wrap(total + point.x - point.y)
    records(i + 1, rounds, total)
  end

  defp walk(rounds) do
    points = for i <- 0..999, do: %{x: i, y: 2}
    Enum.reduce(1..rounds//1, 0, fn _, total -> visit(points, total) end)
  end

  defp words(i, rounds, total) when i >= rounds, do: total

  defp words(i, rounds, total) do
    if "item " <> Integer.to_string(i) == "item 7", do: words(i + 1, rounds, wrap(total + 1)), else: words(i + 1, rounds, total)
  end

  defp visit([], total), do: total
  defp visit([%{x: x, y: y} | rest], total), do: visit(rest, wrap(total + x * y))

  # Elixir integers don't overflow, so keep results within 32 bits as the other versions do.
  defp wrap(value) when is_int(value), do: value

  defp wrap(value) do
    <<wrapped::signed-32>> = <<value::32>>
    wrapped
  end
end

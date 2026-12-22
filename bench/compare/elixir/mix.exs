defmodule Compare.MixProject do
  use Mix.Project

  def project do
    [app: :compare, version: "0.1.0", elixir: "~> 1.18", deps: [{:bandit, "~> 1.6"}, {:plug, "~> 1.16"}, {:finch, "~> 0.19"}]]
  end

  def application, do: [mod: {Compare, []}, extra_applications: [:logger]]
end

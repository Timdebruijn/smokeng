from collections.abc import Iterator, Mapping
from typing import Any

from cmk.server_side_calls.v1 import HostConfig, Secret, SpecialAgentCommand, SpecialAgentConfig


def _commands(params: Mapping[str, Any], host_config: HostConfig) -> Iterator[SpecialAgentCommand]:
    args: list[str | Secret] = ["--url", params["url"]]
    if (token := params.get("token")) is not None:
        # Becomes a password store reference: the token is not on the command line.
        args += ["--token-id", token]
    if not params.get("verify_tls", True):
        args.append("--no-verify-tls")
    args += [
        "--timeout", str(params.get("timeout", 10.0)),
        "--piggyback", params.get("piggyback", "off"),
    ]  # fmt: skip
    yield SpecialAgentCommand(command_arguments=args)


def _parse(params: Mapping[str, Any]) -> Mapping[str, Any]:
    return params


special_agent_smokeng = SpecialAgentConfig(
    name="smokeng",
    parameter_parser=_parse,
    commands_function=_commands,
)

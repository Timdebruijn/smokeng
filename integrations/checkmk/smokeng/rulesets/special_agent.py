from cmk.rulesets.v1 import Help, Label, Title
from cmk.rulesets.v1.form_specs import (
    BooleanChoice,
    DefaultValue,
    DictElement,
    Dictionary,
    Password,
    SingleChoice,
    SingleChoiceElement,
    String,
    TimeMagnitude,
    TimeSpan,
)
from cmk.rulesets.v1.form_specs.validators import LengthInRange, NumberInRange
from cmk.rulesets.v1.rule_specs import SpecialAgent, Topic


def _form() -> Dictionary:
    return Dictionary(
        title=Title("smokeng"),
        help_text=Help(
            "Reads GET /api/v1/status from a smokeng instance and creates one service per series."
        ),
        elements={
            "url": DictElement(
                required=True,
                parameter_form=String(
                    title=Title("smokeng URL"),
                    help_text=Help("Base URL, for example https://smokeng.example.org"),
                    custom_validate=[LengthInRange(min_value=1)],
                ),
            ),
            "token": DictElement(
                parameter_form=Password(
                    title=Title("API token"),
                    help_text=Help(
                        "A smokeng API token with the status capability. Leave it out for an "
                        "instance that needs no authentication, such as one on loopback."
                    ),
                ),
            ),
            "verify_tls": DictElement(
                required=True,
                parameter_form=BooleanChoice(
                    title=Title("Verify the TLS certificate"),
                    label=Label("Verify the certificate"),
                    prefill=DefaultValue(True),
                ),
            ),
            "timeout": DictElement(
                required=True,
                parameter_form=TimeSpan(
                    title=Title("Timeout"),
                    displayed_magnitudes=[TimeMagnitude.SECOND],
                    prefill=DefaultValue(10.0),
                    custom_validate=[NumberInRange(min_value=1.0)],
                ),
            ),
            "piggyback": DictElement(
                required=True,
                parameter_form=SingleChoice(
                    title=Title("Piggyback"),
                    help_text=Help(
                        "Attach each service to a host of its own instead of the host this rule "
                        "applies to. The host must exist in Checkmk."
                    ),
                    elements=[
                        SingleChoiceElement(name="off", title=Title("Off: all services on this host")),
                        SingleChoiceElement(name="host", title=Title("By the target's host (address)")),
                        SingleChoiceElement(
                            name="name", title=Title("By target name (last part of the path)")
                        ),
                    ],
                    prefill=DefaultValue("off"),
                ),
            ),
        },
    )


rule_spec_smokeng = SpecialAgent(
    name="smokeng",
    title=Title("smokeng latency monitor"),
    topic=Topic.NETWORKING,
    parameter_form=_form,
)

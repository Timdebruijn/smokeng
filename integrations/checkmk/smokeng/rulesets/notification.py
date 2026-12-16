from cmk.rulesets.v1 import Help, Label, Title
from cmk.rulesets.v1.form_specs import (
    BooleanChoice,
    DefaultValue,
    DictElement,
    Dictionary,
    Password,
    String,
    TimeMagnitude,
    TimeSpan,
)
from cmk.rulesets.v1.form_specs.validators import LengthInRange, NumberInRange
from cmk.rulesets.v1.rule_specs import NotificationParameters, Topic


def _form() -> Dictionary:
    return Dictionary(
        title=Title("smokeng"),
        help_text=Help(
            "Passes an acknowledgement of a smokeng service on to smokeng, which acknowledges "
            "the alerts firing on that series. Other notifications are ignored."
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
                required=True,
                parameter_form=Password(
                    title=Title("API token"),
                    help_text=Help("A smokeng API token with the ack capability."),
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
        },
    )


# The name is the notification script's: notifications/smokeng.
rule_spec_smokeng_notification = NotificationParameters(
    name="smokeng",
    title=Title("smokeng: pass acknowledgements on"),
    topic=Topic.NOTIFICATIONS,
    parameter_form=_form,
)

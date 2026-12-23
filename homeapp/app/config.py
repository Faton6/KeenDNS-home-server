import os
from dataclasses import dataclass


@dataclass(frozen=True)
class Config:
    studio_url: str | None
    studio_token: str | None


def get_config() -> Config:
    return Config(
        studio_url=os.environ.get("STUDIO_INTERNAL_URL"),
        studio_token=os.environ.get("STUDIO_SERVICE_TOKEN"),
    )

from fastapi import FastAPI

from .studio import router as studio_router

app = FastAPI(title="homeapp api", docs_url=None, redoc_url=None, openapi_url=None)
app.include_router(studio_router)


@app.get("/health")
async def health() -> dict[str, bool]:
    return {"ok": True}

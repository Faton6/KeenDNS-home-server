from fastapi import Depends, FastAPI
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse

from . import calendar_feed, ideas, lab, learning, studio

app = FastAPI(title="homeapp api", docs_url=None, redoc_url=None, openapi_url=None)
app.include_router(studio.router)
app.include_router(ideas.router)
app.include_router(learning.router, dependencies=[Depends(studio.authorize)])
app.include_router(calendar_feed.router)
app.include_router(lab.router)


@app.exception_handler(RequestValidationError)
async def invalid_request(request, error):
    return JSONResponse({"detail": "invalid request"}, status_code=422)


@app.get("/health")
async def health() -> dict[str, bool]:
    return {"ok": True}

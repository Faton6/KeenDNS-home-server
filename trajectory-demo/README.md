# One spike or a sustained shift?

Run `python demo.py` and `python -m unittest` with Python 3.10+ in this directory. No model or downloads required.

Two synthetic reference clouds have centers (0,0) and (6,0). At each step we subtract the distance to the second cloud from the distance to the first, using regularized diagonal Mahalanobis distances. A positive contrast means the point is closer to the second cloud. Three consecutive positive scores trigger review. The spike sequence never fires. The drift sequence fires on step 5. Try setting consecutive=1 to see why one spike matters.

Inspired by [TrajGuard, equations 5–7](https://arxiv.org/html/2604.07727v1). This illustration omits actual activations, layer selection, full covariance, temporal smoothing and threshold calibration. It measures neither safety nor accuracy. A next experiment would compare false alerts per 1,000 benign responses and time to review on held-out, labeled trajectories at matched detection rates.

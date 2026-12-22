"""Synthetic illustration of TrajGuard eq. 5 and persistence, not a reproduction."""
from math import sqrt
from statistics import mean, pvariance

def distance(point, reference):
    # Diagonal covariance only. The ridge keeps constant axes well-defined.
    return sqrt(sum((x-mean(axis))**2/(pvariance(axis)+0.01)
                    for x,axis in zip(point,zip(*reference),strict=True)))

def trace(xs, consecutive=3):
    benign=[(-1,-1),(-1,1),(1,-1),(1,1)]
    risky=[(x+6,y) for x,y in benign]
    streak=0
    for step,x in enumerate(xs,1):
        p=(x,0)
        score=distance(p,benign)-distance(p,risky)
        streak=streak+1 if score>0 else 0
        yield step,round(score,2),streak==consecutive

if __name__=="__main__":
    for name,xs in [("spike",[0,1,5,1,0]),("drift",[0,1,4,5,6])]:
        for step,score,alert in trace(xs):
            print(name,step,score,"REVIEW" if alert else "-")

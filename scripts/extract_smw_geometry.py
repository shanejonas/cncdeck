#!/usr/bin/env python3
"""Extract nominal dimensions from the pinned, locally downloaded SMW STEP files.
Usage: python3 scripts/extract_smw_geometry.py CACHE_DIRECTORY OUTPUT.json
Writes dimensional metadata only, never vendor CAD or a tessellated mesh.
"""
import hashlib, json, re, sys
from pathlib import Path

PLATE='9448b912e058de43393bc18d8e6a522a7f52fc23689038ec575fef0245a1aa37'
VISE='e5948ffd5300e7cf046174121026d0d1127014cd4271d0f0f0a66965b71502a0'
def load(directory, digest):
    b=(directory/(digest+'.original')).read_bytes()
    assert hashlib.sha256(b).hexdigest()==digest, 'Vendor revision changed; review geometry before updating the catalog'
    s=b.decode(); assert "'INCH'" in s or "'inch'" in s
    return {int(i):v for i,v in re.findall(r'#(\d+)\s*=\s*(.*?);',s,re.S)}
def refs(s): return list(map(int,re.findall(r'#(\d+)',s)))
def xyz(e,n): return [float(f) for f in re.search(r'\(([-\d.E+,\s]+)\)\s*\)',e[n]).group(1).split(',')]
def cylinder(e,n):
    v=e[n];assert v.startswith('CYLINDRICAL_SURFACE');a=refs(e[refs(v)[0]])
    return xyz(e,a[0]),xyz(e,a[1]),float(v.rsplit(',',1)[1].strip(' )\n'))
def transform(e,n,p):
    a=refs(e[n]);o,z,x=[xyz(e,i) for i in a];y=[z[1]*x[2]-z[2]*x[1],z[2]*x[0]-z[0]*x[2],z[0]*x[1]-z[1]*x[0]]
    return [o[i]+p[0]*x[i]+p[1]*y[i]+p[2]*z[i] for i in range(3)]
def vertices(e,solid):
    visited=set();todo=[solid];points=[]
    while todo:
        n=todo.pop()
        if n in visited: continue
        visited.add(n)
        if e[n].startswith('VERTEX_POINT'): points.append(xyz(e,refs(e[n])[0]));continue
        todo.extend(refs(e[n]))
    return points
def mm(p):return [round(v*25.4,6) for v in p]
def main():
    directory=Path(sys.argv[1]);plate=load(directory,PLATE);vise=load(directory,VISE)
    holes=[]
    for n,v in plate.items():
        if not v.startswith('CYLINDRICAL_SURFACE'):continue
        p,axis,r=cylinder(plate,n)
        if abs(r*25.4-2.5175)>1e-6:continue
        assert abs(abs(axis[2])-1)<1e-8
        x,y=round(p[0]*25.4+153,6),round(p[1]*25.4+111,6)
        assert x==round(x) and y==round(y)
        holes.append({'id':f'M6-X{int(x):03}-Y{int(y):03}','position':[x,y,0],'step_entity':n})
    holes.sort(key=lambda h:(h['position'][1],h['position'][0]));assert len(holes)==281 and len({h['id'] for h in holes})==281
    fixed=[mm(cylinder(vise,n)[0])[:2] for n in [321,320]]
    pins=[mm(cylinder(vise,n)[0])[:2] for n in [324,343]]
    slots=[mm(transform(vise,4991,cylinder(vise,n)[0]))[:2] for n in [347,346,345,344]]
    assert fixed==[[-60.0,-12.3165],[60.0,-12.3165]]
    assert pins==[[-60.0,7.6835],[60.0,7.6835]]
    components=[]
    for name,solid,placement in [('fixed-base',286,4989),('fixed-jaw',288,4990),('adjustable-base',287,4991),('adjustable-jaw',288,4992)]:
        pts=[mm(transform(vise,placement,p)) for p in vertices(vise,solid)]
        components.append({'id':name,'min':[min(p[i] for p in pts) for i in range(3)],'max':[max(p[i] for p in pts) for i in range(3)]})
    result={'id':'smw-air-m6-rev2-gen3-2025','plate_source':{'url':'https://saundersmachineworks.com/cdn/shop/files/Makera_Carvera_Air_Fixture_Plate_MM.step','sha256':PLATE,'revision':'Rev 2, drawing 2025-04-02; CAD 2025-04-02'},'vise_source':{'url':'https://saundersmachineworks.com/cdn/shop/files/Gen3_Hobby_Mod_Vise_Metric.step','sha256':VISE,'revision':'CAD 2025-03-12'},'units':'mm','plate_size':[306,222,17.78],'holes':holes,'fixed_bolts':fixed,'fixed_pins':pins,'adjustable_slot_ends':slots,'components':components,'support_height_mm':25.4,'minimum_opening_mm':5,'notes':['Nominal M6 coordinates extracted from 281 vertical tap-drill surfaces (5.035 mm modeled diameter); classification checked against SMW Rev 2 drawing. Not a filled regular grid.','STEP length units are inches, converted exactly by 25.4. Plate coordinates add (153,111) to vendor XY.','Fixed base bolt centers are 120 mm apart; locating pins are 20 mm behind the bolts. Adjustable base has two 6 mm wide slots with 20 mm center travel.','Opening is the gap between CAD parallel ledge tips. Inserts are absent from supplied STEP; their contact offsets and installed clamping dimensions remain unverified.','Physical plate revision, pin fits, bolt engagement, installation and machine registration remain unverified.']}
    Path(sys.argv[2]).write_text(json.dumps(result,indent=2)+'\n')
    print(json.dumps({k:result[k] for k in ['fixed_bolts','fixed_pins','adjustable_slot_ends','components']},indent=2))
if __name__=='__main__':main()

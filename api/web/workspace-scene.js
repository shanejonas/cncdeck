import * as THREE from './vendor/three.module.js';
import {OrbitControls} from './vendor/OrbitControls.js';

export function createScene(host, fixtures) {
  let renderer;
  try { renderer=new THREE.WebGLRenderer({antialias:true,alpha:false,preserveDrawingBuffer:true}); }
  catch { host.insertAdjacentHTML('afterbegin','<p class="ws-canvas-fallback">WebGL 2 is unavailable. Setup fields and dimension tables remain available.</p>'); return {update(){},view(){},dispose(){},plan(){},measurement(){},preflight(){},drawToolpath(){},setSpindlePosition(){},renderDexelStock(){},clearDexelStock(){},renderCadTarget(){},clearCadTarget(){},renderForceToolpath(){},clearForceToolpath(){},highlightForceMove(){},renderSurfaceMapOverlay(){},clearSurfaceMapOverlay(){},renderSurfaceGridPreview(){},clearSurfaceGridPreview(){},onMovePick(){},animateStockFlip(_,cb){cb?.()},showModel(){throw new Error('CAD viewing requires WebGL 2. Original model remains cached.')}}; }
  renderer.setPixelRatio(Math.min(window.devicePixelRatio,2));renderer.setClearColor(0x101012);
  renderer.outputColorSpace=THREE.SRGBColorSpace;host.prepend(renderer.domElement);
  const scene=new THREE.Scene();
  scene.add(new THREE.HemisphereLight(0xefede9,0x353539,2.2));
  const light=new THREE.DirectionalLight(0xffffff,3.1);light.position.set(100,-140,400);scene.add(light);
  const fill=new THREE.DirectionalLight(0x8baec6,1.4);fill.position.set(400,350,240);scene.add(fill);
  const world=new THREE.Group();scene.add(world);
  let camera,controls,setup,currentView='perspective',planGroup=new THREE.Group(),modelGroup=null,fitGroup=new THREE.Group(),programGroup=new THREE.Group(),forceGroup=new THREE.Group(),highlightGroup=new THREE.Group(),spindleGroup=new THREE.Group(),dexelGroup=new THREE.Group(),cadTargetGroup=new THREE.Group(),surfaceMapGroup=new THREE.Group(),surfaceGridPreviewGroup=new THREE.Group(),stockGroup=null,stockMesh=null,plateModel=null,viseModel=null,insertModel=null,holeCallback=null,movePickCallback=null,mountStatuses=[],pointerStart=null;
  let spindleRig=null,lastSpindlePos=null,lastSpindleState=null,lastSpindleToolKey='',lastSpindleToolSpec=null,dexelState=null,cadTargetState=null,forceMoveStats=[],highlightedMoveIndex=-1,flipAnimFrame=null;
  scene.add(planGroup);
  scene.add(fitGroup,programGroup,forceGroup,highlightGroup,spindleGroup,dexelGroup,cadTargetGroup,surfaceMapGroup,surfaceGridPreviewGroup);
  const holeGroup=new THREE.Group();scene.add(holeGroup);
  const target=new THREE.Vector3(153,111,20);
  const labelLayer=document.createElement('div');labelLayer.className='ws-jaw-labels';host.append(labelLayer);
  let jawLabels=[];
  function positionLabels(){
    const hideAll=!!modelGroup||surfaceGridPreviewGroup.children.length>0||surfaceMapGroup.children.length>0||host.clientWidth<520;
    labelLayer.hidden=hideAll;
    if(hideAll)return;
    const occupied=[];
    for(const {element,position} of jawLabels){
      const p=position.clone().project(camera);
      element.hidden=p.z < -1||p.z > 1||Math.abs(p.x)>1||Math.abs(p.y)>1;
      if(element.hidden)continue;
      const x=(p.x+1)*host.clientWidth/2;let y=(1-p.y)*host.clientHeight/2;
      for(const previous of occupied)if(Math.abs(x-previous.x)<140&&Math.abs(y-previous.y)<30)y=previous.y-32;
      occupied.push({x,y});element.style.left=x+'px';element.style.top=y+'px';
    }
  }
  const render=()=>{renderer.render(scene,camera);positionLabels()};
  function resize(){const w=host.clientWidth,h=host.clientHeight;renderer.setSize(w,h);if(camera?.isPerspectiveCamera){camera.aspect=w/h;camera.updateProjectionMatrix()}else if(camera){const span=Math.max(190,((setup?.plate.size[0]||306)+60)/2/(w/h));host.dataset.viewHeightMm=String(span*2);camera.left=-span*w/h;camera.right=span*w/h;camera.top=span;camera.bottom=-span;camera.updateProjectionMatrix()}if(camera)render()}
  function view(name){currentView=name;controls?.dispose();const w=host.clientWidth,h=host.clientHeight;
    if(name==='perspective'){camera=new THREE.PerspectiveCamera(38,w/h,1,3000);camera.up.set(0,0,1);camera.position.copy(target).add(new THREE.Vector3(285,-340,300).normalize().multiplyScalar(Math.max(535,(Math.hypot(setup?.plate.size[0]||306,setup?.plate.size[1]||222)+80)/(2*Math.tan(19*Math.PI/180)*(w/h)))))}
    else {camera=new THREE.OrthographicCamera(-200*w/h,200*w/h,200,-200,1,3000);camera.up.set(0,name==='top'?1:0,name==='top'?0:1);camera.position.copy(target).add(name==='top'?new THREE.Vector3(0,0,700):name==='front'?new THREE.Vector3(0,-700,0):new THREE.Vector3(700,0,0))}
    camera.lookAt(target);controls=new OrbitControls(camera,renderer.domElement);controls.target.copy(target);controls.enableRotate=name==='perspective';controls.minDistance=100;controls.maxDistance=1500;controls.maxPolarAngle=name==='perspective'?Math.PI*.49:Math.PI;controls.addEventListener('change',render);controls.update();resize();host.dataset.view=name;
  }
  function disposeObject(obj){obj.traverse(o=>{o.geometry?.dispose();if(o.material){for(const m of Array.isArray(o.material)?o.material:[o.material]){m.map?.dispose();m.dispose()}}})}
  function clear(group){for(const o of [...group.children]){disposeObject(o);group.remove(o)}}
  const mat=(color,metalness=.35,roughness=.55)=>new THREE.MeshStandardMaterial({color,metalness,roughness});
  function edges(mesh,color=0x787879){const e=new THREE.LineSegments(new THREE.EdgesGeometry(mesh.geometry,30),new THREE.LineBasicMaterial({color,transparent:true,opacity:.45}));mesh.add(e)}
  function box(group,size,pos,color,edge=true){const m=new THREE.Mesh(new THREE.BoxGeometry(...size),mat(color));m.position.set(...pos);group.add(m);if(edge)edges(m);return m}
  function line(group,points,color,opacity=1){const l=new THREE.Line(new THREE.BufferGeometry().setFromPoints(points.map(p=>new THREE.Vector3(...p))),new THREE.LineBasicMaterial({color,transparent:opacity<1,opacity}));group.add(l);return l}
  function text(group,label,pos,color='#c7c2bb',size=7){const canvas=document.createElement('canvas');canvas.height=96;const c=canvas.getContext('2d');c.font='36px monospace';canvas.width=Math.max(192,Math.ceil(c.measureText(label).width)+32);c.font='36px monospace';c.textAlign='center';c.textBaseline='middle';c.fillStyle=color;c.fillText(label,canvas.width/2,48);const texture=new THREE.CanvasTexture(canvas);const sprite=new THREE.Sprite(new THREE.SpriteMaterial({map:texture,depthTest:false,transparent:true}));sprite.position.set(...pos);sprite.scale.set(size*canvas.width/canvas.height,size,1);group.add(sprite)}
  function screw(group,x,y,z,r=3){const geo=new THREE.CylinderGeometry(r,r,2,6);geo.rotateX(Math.PI/2);const m=new THREE.Mesh(geo,mat(0x29292c,.7));m.position.set(x,y,z);group.add(m)}
  function axes(group,origin,length=25){const colors=[0xdc826c,0x75c89a,0x79aee0];['X','Y','Z'].forEach((a,i)=>{const end=[...origin];end[i]+=length;line(group,[origin,end],colors[i]);text(group,a,end,'#cad9d0',12)})}
  function drawVise(v){const j=v.jaws;if(!j)return;fixtures.components.forEach((p,i)=>{const kind=i<2?'fixed':'adjustable',mount=j[kind],g=new THREE.Group();g.position.set(...mount.pose.position);g.rotation.z=mount.pose.yaw_degrees*Math.PI/180;world.add(g);const shift=i<2?-fixtures.components[1].min[1]:-fixtures.components[3].max[1],m=viseModel?.meshes[i];if(m){const geo=new THREE.BufferGeometry();geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));geo.setIndex(m.indices);geo.computeVertexNormals();const mesh=new THREE.Mesh(geo,mat(kind==='fixed'?(i%2?0xd3a37b:0xb76a32):(i%2?0xa9bbc8:0x728fa7)));mesh.position.y=shift;g.add(mesh)}else if(i%2&&j.insert_profile){const c=fixtures.smooth_insert,sign=kind==='fixed'?1:-1,depth=p.max[1]-p.min[1],width=p.max[0]-p.min[0],floor=c.top_height_mm-c.size_mm[2];box(g,[width,depth,floor-p.min[2]],[0,sign*depth/2,(floor+p.min[2])/2],kind==='fixed'?0xd3a37b:0xa9bbc8);box(g,[width,c.contact_inset_mm,c.support_height_mm-floor],[0,sign*c.contact_inset_mm/2,(floor+c.support_height_mm)/2],kind==='fixed'?0xd3a37b:0xa9bbc8);const rear=c.contact_inset_mm+c.size_mm[1];box(g,[width,depth-rear,p.max[2]-floor],[0,sign*(rear+depth)/2,(floor+p.max[2])/2],kind==='fixed'?0xd3a37b:0xa9bbc8)}else box(g,p.max.map((n,k)=>n-p.min[k]),p.min.map((n,k)=>(n+p.max[k])/2+(k===1?shift:0)),kind==='fixed'?(i%2?0xd3a37b:0xb76a32):(i%2?0xa9bbc8:0x728fa7));});
    if(j.insert_profile){const c=fixtures.smooth_insert;for(const kind of ['fixed','adjustable']){const mount=j[kind],group=new THREE.Group();group.position.set(...mount.pose.position);group.rotation.z=mount.pose.yaw_degrees*Math.PI/180;world.add(group);const bar=new THREE.Group();bar.position.set(0,(kind==='fixed'?1:-1)*c.fixed_offset_mm[1],c.top_height_mm);if(kind==='adjustable')bar.rotation.z=Math.PI;group.add(bar);if(insertModel){for(const m of insertModel.meshes){const geo=new THREE.BufferGeometry();geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));geo.setIndex(m.indices);geo.computeVertexNormals();bar.add(new THREE.Mesh(geo,mat(0x44484b,.7,.35)))}}else{box(bar,c.size_mm,[0,0,-c.size_mm[2]/2],0x44484b);for(const x of c.mount_centers_x_mm)screw(bar,x,0,-1,2.7)}}}
    for(const kind of ['fixed','adjustable']){
      const component=fixtures.components[kind==='fixed'?1:3],mount=j[kind];
      const depth=component.max[1]-component.min[1];
      const width=component.max[0]-component.min[0];
      const outerY=kind==='fixed'?(depth+14):(-depth-16);
      const offsetX=kind==='fixed'?(-width*0.28):(-width*0.38);
      const position=new THREE.Vector3(offsetX,outerY,component.max[2]+6);
      position.applyAxisAngle(new THREE.Vector3(0,0,1),mount.pose.yaw_degrees*Math.PI/180).add(new THREE.Vector3(...mount.pose.position));
      const element=document.createElement('span');element.className='ws-jaw-label ws-jaw-'+kind;element.dataset.jawKind=kind;element.dataset.viseId=v.id;
      element.textContent=(setup.vises.length>1?v.id+' · ':'')+(kind==='fixed'?'Fixed jaw':'Adjustable jaw');labelLayer.append(element);jawLabels.push({element,position});
    }
    if(j.registration){const r=j.registration,g=new THREE.Group();g.position.set(...r.face.position);g.rotation.z=r.face.yaw_degrees*Math.PI/180;world.add(g);const z=j.reference.contact_height_mm,color=r.state==='simulated'?0x75dbed:0xff8480;line(g,[[-j.reference.sample_span_mm/2,0,z],[j.reference.sample_span_mm/2,0,z]],color);text(g,r.state==='simulated'?'SIMULATED FACE':'STALE FACE',[0,0,z+10],r.state==='simulated'?'#9cdef0':'#ff8480',10);}
  }
  function drawFixtureItem(f){
    if(!f||!f.pose||!Array.isArray(f.size)||f.size.length<3)return;
    const [sx,sy,sz]=f.size;
    const g=new THREE.Group();
    g.position.set(...f.pose.position);
    g.rotation.z=(f.pose.yaw_degrees||0)*Math.PI/180;
    world.add(g);
    const k=f.kind||'toe_clamp';
    if(k==='locating_pin'){
      const r=Math.max(1,Math.min(sx,sy)/2);
      const pinGeo=new THREE.CylinderGeometry(r,r,sz,22);
      pinGeo.rotateX(Math.PI/2);
      const pin=new THREE.Mesh(pinGeo,mat(0xd8e0e7,.72,.26));
      pin.position.set(0,0,sz/2);
      g.add(pin);
      edges(pin,0x9ca6b0);
    } else if(k==='toe_clamp'){
      box(g,[sx,sy,sz*0.72],[0,0,sz*0.36],0x47505b);
      box(g,[sx*0.34,sy*0.86,sz*0.28],[sx*0.28,0,sz*0.86],0xff8a36);
      screw(g,-sx*0.18,0,sz*0.76,3.2);
    } else if(k==='step_clamp'){
      box(g,[sx,sy*0.76,sz*0.34],[0,0,sz*0.64],0x5a6470);
      box(g,[sx*0.32,sy*0.92,sz*0.52],[-sx*0.28,0,sz*0.26],0x383e47);
      const studGeo=new THREE.CylinderGeometry(3,3,sz,14);
      studGeo.rotateX(Math.PI/2);
      const stud=new THREE.Mesh(studGeo,mat(0xcfd6dc,.75,.28));
      stud.position.set(0,0,sz/2);
      g.add(stud);
    } else if(k==='spoilboard'){
      const m=new THREE.Mesh(new THREE.BoxGeometry(sx,sy,sz),mat(0xa6855b,.08,.86));
      m.position.set(0,0,sz/2);
      g.add(m);
      edges(m,0x7d6241);
    } else if(k==='tape_bed'){
      const m=new THREE.Mesh(new THREE.BoxGeometry(sx,sy,Math.max(sz,0.6)),new THREE.MeshStandardMaterial({color:0x3288bd,metalness:.1,roughness:.6,transparent:true,opacity:.72}));
      m.position.set(0,0,Math.max(sz,0.6)/2);
      g.add(m);
      edges(m,0x5ec2e8);
    } else if(k==='soft_jaw'){
      const m=new THREE.Mesh(new THREE.BoxGeometry(sx,sy,sz),mat(0xc2ccd6,.62,.34));
      m.position.set(0,0,sz/2);
      g.add(m);
      edges(m,0x7e8a96);
    } else {
      box(g,[sx,sy,sz],[0,0,sz/2],0x6c879e);
    }
    if(k!=='spoilboard'&&k!=='tape_bed'){
      const label=(f.name||f.id||'Fixture').slice(0,22);
      text(g,label,[0,0,sz+7],'#e0dbd3',8.5);
    }
  }
  function update(s){setup=s;labelLayer.replaceChildren();jawLabels=[];stockGroup=null;stockMesh=null;host.dataset.insertGeometry=s.vises.some(v=>v.jaws?.insert_profile)?(insertModel?'vendor-cad':'nominal-fallback'):'unspecified';host.dataset.plateGeometry=plateModel&&s.plate.visual.model_id?'vendor-cad':'simplified';clear(world);const [w,h,t]=s.plate.size;
    for(let x=-60;x<=w+60;x+=20)line(world,[[x,-60,-1],[x,h+60,-1]],0x343437,.55);
    for(let y=-60;y<=h+60;y+=20)line(world,[[-60,y,-1],[w+60,y,-1]],0x343437,.55);
    const shape=new THREE.Shape();shape.moveTo(0,0);shape.lineTo(w,0);shape.lineTo(w,h-20);shape.lineTo(w-20,h-20);shape.lineTo(w-20,h);shape.lineTo(0,h);shape.closePath();
    const plate=new THREE.Mesh(new THREE.ExtrudeGeometry(shape,{depth:t,bevelEnabled:false}),mat(0x84948f,.55,.48));world.add(plate);edges(plate);
    const holeGeo=new THREE.CircleGeometry(2.6,16);const pitch=s.plate.pitch_mm;
    const holes=fixtures.holes.map(h=>h.position.slice(0,2));
    const holeMesh=new THREE.InstancedMesh(holeGeo,mat(0x17231f,0,.9),holes.length);const matrix=new THREE.Matrix4();holes.forEach(([x,y],i)=>{matrix.makeTranslation(x,y,t+.05);holeMesh.setMatrixAt(i,matrix)});world.add(holeMesh);
    if(plateModel&&s.plate.visual.model_id){plate.visible=false;holeMesh.visible=false;const group=new THREE.Group();group.position.set(...s.plate.visual.offset);group.rotation.set(...s.plate.visual.rotation_degrees.map(v=>v*Math.PI/180));world.add(group);for(const m of plateModel.meshes){const geo=new THREE.BufferGeometry();geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));geo.setIndex(m.indices);geo.computeVertexNormals();group.add(new THREE.Mesh(geo,mat(0x9b9b99,.5,.5)))}}
    s.vises.forEach(drawVise);
    (s.fixtures||[]).forEach(drawFixtureItem);
    if(!s.stock.removed_for_setup){stockGroup=new THREE.Group();stockGroup.position.set(...s.stock.pose.position);stockGroup.rotation.z=s.stock.pose.yaw_degrees*Math.PI/180;world.add(stockGroup);stockMesh=box(stockGroup,s.stock.size,[0,0,s.stock.size[2]/2],0xc6a369);
    const [sx,sy,sz]=s.stock.size;
    line(stockGroup,[[-sx/2,-sy/2-9,sz+1],[sx/2,-sy/2-9,sz+1]],0xd1b57e);text(stockGroup,`${sx.toFixed(1)} mm`,[0,-sy/2-18,sz+1],'#e2c58d',18);
    text(stockGroup,`${sy.toFixed(1)} mm`,[sx/2+23,0,sz],'#e2c58d',18);
    if(dexelGroup.children.length>0)stockGroup.visible=false;
    else if(cadTargetState)setStockTranslucent(true);}
    const origin=new THREE.Group();origin.position.set(...s.work_origin.position);origin.position.z+=.3;origin.rotation.z=s.work_origin.yaw_degrees*Math.PI/180;world.add(origin);axes(origin,[0,0,0],24);text(world,'PLATE 0,0',[0,-17,0],'#aaa6a0',11);
    text(world,`${w} × ${h} mm · M6 / ${pitch} mm`,[w/2,-32,0],'#b2aca4',16);
    target.set(w/2,h/2,20);drawHoles();if(lastSpindlePos)setSpindlePosition(lastSpindlePos,lastSpindleState,false,lastSpindleToolSpec);render();
  }
  function spindleColorFor(machineState){
    if(machineState==='Idle')return 0x34d399;
    if(machineState==='Run')return 0xff8a36;
    if(machineState==='Alarm')return 0xff5c5c;
    if(machineState==='Tool')return 0x5ec2e8;
    return 0xedc46a;
  }
  function normalizeSpindleTool(toolSpec){
    if(!toolSpec||typeof toolSpec!=='object'){
      return {isProbe:false,kind:'endmill',dia:6.35,shankDia:6.35,loc:16,stickout:24,holderDia:19};
    }
    const num=Number(toolSpec.number);
    const kind=String(toolSpec.kind||'').toLowerCase();
    const isProbe=num===999990||kind==='probe'||kind==='touch_probe';
    if(isProbe){
      const ballDia=Number(toolSpec.diameter_mm)>0?Number(toolSpec.diameter_mm):2.0;
      const stickout=Number(toolSpec.stickout_mm)>10?Number(toolSpec.stickout_mm):22.0;
      return {isProbe:true,kind:'probe',dia:ballDia,shankDia:Math.max(1.2,ballDia*0.7),loc:ballDia,stickout,holderDia:30};
    }
    const dia=Math.max(0.4,Math.min(25,Number(toolSpec.diameter_mm)||6.35));
    const stickout=Math.max(6,Math.min(90,Number(toolSpec.stickout_mm)||Math.max(19,dia*3.5)));
    const loc=Math.max(2,Math.min(stickout,Number(toolSpec.flute_length_mm)||Math.min(stickout,dia*3)));
    const shankDia=Math.max(dia,Math.min(10,Number(toolSpec.shank_diameter_mm)||(dia<=3.2?3.175:dia<=6.4?6.35:dia)));
    const holderDia=Math.max(shankDia+4,Math.min(34,Number(toolSpec.holder_diameter_mm)||19));
    return {isProbe:false,kind:kind||'endmill',dia,shankDia,loc,stickout,holderDia};
  }
  function ensureSpindleRig(toolSpec){
    const spec=normalizeSpindleTool(toolSpec);
    const key=`${spec.isProbe?1:0}:${spec.kind}:${spec.dia.toFixed(2)}:${spec.shankDia.toFixed(2)}:${spec.loc.toFixed(2)}:${spec.stickout.toFixed(2)}:${spec.holderDia.toFixed(1)}`;
    if(spindleRig && lastSpindleToolKey===key)return spindleRig;
    if(spindleRig){
      clear(spindleGroup);
      spindleRig=null;
    }
    lastSpindleToolKey=key;
    const root=new THREE.Group();
    const tipMat=new THREE.MeshStandardMaterial({color:spec.isProbe?0xef4444:0xd8b96a,emissive:0x34d399,emissiveIntensity:.18,roughness:.28,metalness:.72});
    const shankMat=new THREE.MeshStandardMaterial({color:0x8e959e,roughness:.32,metalness:.78});
    const colletMat=new THREE.MeshStandardMaterial({color:0x3c4149,emissive:0x34d399,emissiveIntensity:.12,roughness:.42,metalness:.68});
    const bodyMat=new THREE.MeshStandardMaterial({color:0x2b2d32,transparent:true,opacity:.56,roughness:.45,metalness:.55});
    const ringMat=new THREE.MeshBasicMaterial({color:0x34d399,transparent:true,opacity:.92});

    const r=spec.dia*0.5;
    const sr=spec.shankDia*0.5;
    const hr=spec.holderDia*0.5;
    const nutH=spec.isProbe?24:14;
    const spindleR=Math.max(hr+5,21);

    if(spec.isProbe){
      const ball=new THREE.Mesh(new THREE.SphereGeometry(r,16,12),tipMat);
      ball.position.z=r;
      root.add(ball);
      const stemLen=Math.max(2,spec.stickout-r);
      const stemGeo=new THREE.CylinderGeometry(sr,sr,stemLen,16);stemGeo.rotateX(Math.PI/2);
      const stem=new THREE.Mesh(stemGeo,shankMat);
      stem.position.z=r+stemLen*0.5;
      root.add(stem);
      const probeBodyGeo=new THREE.CylinderGeometry(hr,hr,nutH,24);probeBodyGeo.rotateX(Math.PI/2);
      const probeBody=new THREE.Mesh(probeBodyGeo,colletMat);
      probeBody.position.z=spec.stickout+nutH*0.5;
      root.add(probeBody);
    }else{
      // Cutting flute section from Z=0 up to flute_length_mm.
      if(spec.kind==='ballnose'){
        const ball=new THREE.Mesh(new THREE.SphereGeometry(r,18,12),tipMat);
        ball.position.z=r;
        root.add(ball);
        const cylLen=Math.max(0.5,spec.loc-r);
        const cylGeo=new THREE.CylinderGeometry(r,r,cylLen,20);cylGeo.rotateX(Math.PI/2);
        const cyl=new THREE.Mesh(cylGeo,tipMat);
        cyl.position.z=r+cylLen*0.5;
        root.add(cyl);
      }else if(spec.kind==='drill'||spec.kind==='chamfer'||spec.kind==='vbit'){
        const coneH=Math.min(spec.loc,spec.kind==='drill'?r*0.75:r);
        const coneGeo=new THREE.ConeGeometry(r,coneH,20);coneGeo.rotateX(-Math.PI/2);
        const cone=new THREE.Mesh(coneGeo,tipMat);
        cone.position.z=coneH*0.5;
        root.add(cone);
        const cylLen=spec.loc-coneH;
        if(cylLen>0.3){
          const cylGeo=new THREE.CylinderGeometry(r,r,cylLen,20);cylGeo.rotateX(Math.PI/2);
          const cyl=new THREE.Mesh(cylGeo,tipMat);
          cyl.position.z=coneH+cylLen*0.5;
          root.add(cyl);
        }
      }else{
        const fluteGeo=new THREE.CylinderGeometry(r,r,spec.loc,20);fluteGeo.rotateX(Math.PI/2);
        const flute=new THREE.Mesh(fluteGeo,tipMat);
        flute.position.z=spec.loc*0.5;
        root.add(flute);
      }
      // Unfluted shank from flute_length_mm up to stickout_mm (collet nut face).
      const shankLen=spec.stickout-spec.loc;
      if(shankLen>0.3){
        const shankGeo=new THREE.CylinderGeometry(sr,sr,shankLen,18);shankGeo.rotateX(Math.PI/2);
        const shank=new THREE.Mesh(shankGeo,shankMat);
        shank.position.z=spec.loc+shankLen*0.5;
        root.add(shank);
      }
      // ER11 / Carvera Air collet nut starting at exact stickout_mm above cutter tip.
      const colletGeo=new THREE.CylinderGeometry(hr,hr*0.92,nutH,20);colletGeo.rotateX(Math.PI/2);
      const collet=new THREE.Mesh(colletGeo,colletMat);
      collet.position.z=spec.stickout+nutH*0.5;
      root.add(collet);
    }

    // Spindle nose / housing above collet nut.
    const bodyZ=spec.stickout+nutH;
    const bodyH=30;
    const bodyGeo=new THREE.CylinderGeometry(spindleR,spindleR*0.94,bodyH,24);bodyGeo.rotateX(Math.PI/2);
    const body=new THREE.Mesh(bodyGeo,bodyMat);body.position.z=bodyZ+bodyH*0.5;root.add(body);
    const ring=new THREE.Mesh(new THREE.TorusGeometry(spindleR+0.4,.85,10,32),ringMat);ring.position.z=bodyZ+4;root.add(ring);

    const laserMat=new THREE.LineBasicMaterial({color:0x34d399,transparent:true,opacity:.78,depthTest:true});
    const laserGeo=new THREE.BufferGeometry().setFromPoints([new THREE.Vector3(0,0,0),new THREE.Vector3(0,0,-20)]);
    const laser=new THREE.Line(laserGeo,laserMat);root.add(laser);
    const reticle=new THREE.Group();
    const crossMat=new THREE.LineBasicMaterial({color:0x34d399,transparent:true,opacity:.88,depthTest:false});
    const crossGeo=new THREE.BufferGeometry().setFromPoints([
      new THREE.Vector3(-7,0,0),new THREE.Vector3(7,0,0),
      new THREE.Vector3(0,-7,0),new THREE.Vector3(0,7,0)
    ]);
    reticle.add(new THREE.LineSegments(crossGeo,crossMat));
    const reticleRingMat=new THREE.MeshBasicMaterial({color:0x34d399,transparent:true,opacity:.88,side:THREE.DoubleSide,depthTest:false});
    reticle.add(new THREE.Mesh(new THREE.RingGeometry(Math.max(2.2,r),Math.max(3.1,r+0.9),24),reticleRingMat));
    const reticleDotMat=new THREE.MeshBasicMaterial({color:0x34d399,transparent:true,opacity:.96,side:THREE.DoubleSide,depthTest:false});
    const reticleDot=new THREE.Mesh(new THREE.CircleGeometry(1.15,18),reticleDotMat);
    reticleDot.position.z=0.05;
    reticle.add(reticleDot);
    reticle.renderOrder=20;
    root.add(reticle);
    spindleGroup.add(root);
    spindleRig={root,tipMat,colletMat,ringMat,laser,laserMat,reticle,crossMat,reticleRingMat,reticleDotMat,isProbe:spec.isProbe};
    return spindleRig;
  }
  function stockPlateAABB(){
    if(!setup?.stock||setup.stock.removed_for_setup)return null;
    const pos=setup.stock.pose?.position;
    const sz=setup.stock.size;
    if(!pos||!sz||sz[0]<=0||sz[1]<=0||sz[2]<=0)return null;
    const yaw=(setup.stock.pose?.yaw_degrees||0)*Math.PI/180;
    const c=Math.abs(Math.cos(yaw)),s=Math.abs(Math.sin(yaw));
    const hx=(sz[0]*c+sz[1]*s)*0.5;
    const hy=(sz[0]*s+sz[1]*c)*0.5;
    return {
      minX:pos[0]-hx,maxX:pos[0]+hx,
      minY:pos[1]-hy,maxY:pos[1]+hy,
      bottomZ:pos[2],topZ:pos[2]+sz[2],
      centerX:pos[0],centerY:pos[1],
      sizeX:hx*2,sizeY:hy*2,yawRad:yaw,rawSize:sz,
    };
  }
  function pointInsideStockXY(px,py,aabb){
    if(!aabb)return false;
    const dx=px-aabb.centerX,dy=py-aabb.centerY;
    const c=Math.cos(-aabb.yawRad),s=Math.sin(-aabb.yawRad);
    const lx=dx*c-dy*s,ly=dx*s+dy*c;
    return Math.abs(lx)<=aabb.rawSize[0]*0.5+0.05 && Math.abs(ly)<=aabb.rawSize[1]*0.5+0.05;
  }
  function setSpindlePosition(plateVec3,machineState='Idle',shouldRender=true,toolSpec=null){
    if(!Array.isArray(plateVec3)||plateVec3.length<3||!plateVec3.every(Number.isFinite)){
      lastSpindlePos=null;lastSpindleState=null;lastSpindleToolSpec=null;
      if(spindleRig){spindleRig.root.visible=false}
      if(shouldRender&&camera)render();
      return;
    }
    lastSpindlePos=[plateVec3[0],plateVec3[1],plateVec3[2]];
    lastSpindleState=machineState;
    lastSpindleToolSpec=toolSpec||lastSpindleToolSpec;
    const rig=ensureSpindleRig(lastSpindleToolSpec);
    const hex=spindleColorFor(machineState);
    rig.root.visible=true;
    rig.root.position.set(plateVec3[0],plateVec3[1],plateVec3[2]);
    if(!rig.isProbe){
      rig.tipMat.emissive.setHex(hex);
    }
    rig.colletMat.emissive.setHex(hex);
    rig.ringMat.color.setHex(hex);
    rig.laserMat.color.setHex(hex);
    rig.crossMat.color.setHex(hex);
    rig.reticleRingMat.color.setHex(hex);
    rig.reticleDotMat.color.setHex(hex);
    const plateTop=setup?.plate?.size?.[2]??17.8;
    const stockBox=stockPlateAABB();
    const overStock=!!(stockBox && pointInsideStockXY(plateVec3[0],plateVec3[1],stockBox));
    const surfaceZ=overStock ? stockBox.topZ : plateTop;
    const dropZ=Math.min(0,surfaceZ-plateVec3[2]);
    const aboveSurface=plateVec3[2]>=surfaceZ-0.5;
    rig.laser.visible=aboveSurface && dropZ<-0.25;
    rig.reticle.visible=aboveSurface;
    const pos=rig.laser.geometry.attributes.position;
    pos.setXYZ(0,0,0,0);
    pos.setXYZ(1,0,0,dropZ);
    pos.needsUpdate=true;
    rig.laser.geometry.computeBoundingSphere();
    rig.reticle.position.set(0,0,dropZ+0.25);
    if(shouldRender&&camera)render();
  }
  function addToolpath(group,moves,progressIndex=-1){
    if(!Array.isArray(moves)||!moves.length)return;
    const positions=[],colors=[];
    const rapidColor=new THREE.Color(0x5ec2e8);
    const cutColor=new THREE.Color(0xff8a36);
    const overlapColor=new THREE.Color(0xff5c5c);
    const doneColor=new THREE.Color(0x34d399);
    for(let idx=0;idx<moves.length;idx++){
      const m=moves[idx];
      const pts=Array.isArray(m.sampled_plate_mm)&&m.sampled_plate_mm.length>=2
        ? m.sampled_plate_mm
        : (m.start_plate_mm&&m.end_plate_mm?[m.start_plate_mm,m.end_plate_mm]:null);
      if(!pts)continue;
      const isRapid=m.motion==='G0'||m.motion==='G00';
      const color=m.possible_overlaps?.length
        ? overlapColor
        : (progressIndex>=0&&idx<progressIndex ? doneColor : (isRapid ? rapidColor : cutColor));
      for(let i=0;i<pts.length-1;i++){
        const a=pts[i],b=pts[i+1];
        if(!a||!b)continue;
        positions.push(a[0],a[1],a[2],b[0],b[1],b[2]);
        colors.push(color.r,color.g,color.b,color.r,color.g,color.b);
      }
    }
    if(positions.length){
      const geo=new THREE.BufferGeometry();
      geo.setAttribute('position',new THREE.Float32BufferAttribute(positions,3));
      geo.setAttribute('color',new THREE.Float32BufferAttribute(colors,3));
      group.add(new THREE.LineSegments(geo,new THREE.LineBasicMaterial({vertexColors:true,depthTest:false})));
    }
  }
  function drawToolpath(moves,progressIndex=-1){clear(programGroup);addToolpath(programGroup,moves,progressIndex);render()}
  function plan(p){clear(planGroup);clear(fitGroup);if(p){for(const path of p.paths||[]){if(path.kind!=='search')line(planGroup,[path.start,path.end],0x6b919d,.35)}for(const contact of p.contacts||[]){line(planGroup,[contact.start,contact.end],0x87c9e5);const dot=new THREE.Mesh(new THREE.SphereGeometry(1.8,12,8),mat(0x64e3a4,0));dot.position.set(...(contact.contact||contact.expected||contact.end));planGroup.add(dot)}}render()}
  function measurement(m){plan(m);if(m?.preview_stock){const s=m.preview_stock,g=new THREE.Group();g.position.set(...s.pose.position);g.rotation.z=s.pose.yaw_degrees*Math.PI/180;const geo=new THREE.BoxGeometry(...s.size);const mesh=new THREE.LineSegments(new THREE.EdgesGeometry(geo),new THREE.LineBasicMaterial({color:0x75dbed,depthTest:false}));geo.dispose();mesh.position.z=s.size[2]/2;g.add(mesh);fitGroup.add(g);text(g,'SIMULATED FIT',[0,0,s.size[2]+15],'#9cdef0',14)}render()}
  function preflight(p){clear(programGroup);if(p?.plate_bounds){const {min,max}=p.plate_bounds,geo=new THREE.BoxGeometry(...max.map((v,i)=>Math.max(v-min[i],.05))),mesh=new THREE.LineSegments(new THREE.EdgesGeometry(geo),new THREE.LineBasicMaterial({color:0xeb995f,depthTest:false}));geo.dispose();mesh.position.set(...min.map((v,i)=>(v+max[i])/2));programGroup.add(mesh)}if(p?.move_clearance)addToolpath(programGroup,p.move_clearance.checked_moves);render()}
  function decodeMask(raw,expectedLen){
    if(!raw)return null;
    if(raw instanceof Uint8Array)return raw;
    if(Array.isArray(raw))return Uint8Array.from(raw);
    if(typeof raw==='string'){
      try{
        const bin=atob(raw);
        const out=new Uint8Array(bin.length);
        for(let i=0;i<bin.length;i++)out[i]=bin.charCodeAt(i);
        return out.length>=expectedLen?out:null;
      }catch{return null}
    }
    return null;
  }
  function setStockTranslucent(translucent){
    if(!stockMesh?.material)return;
    stockMesh.material.transparent=!!translucent;
    stockMesh.material.opacity=translucent?0.30:1.0;
    stockMesh.material.depthWrite=!translucent;
    stockMesh.material.needsUpdate=true;
  }
  function clearCadTarget(shouldRender=true){
    clear(cadTargetGroup);
    cadTargetState=null;
    setStockTranslucent(false);
    if(shouldRender&&camera)render();
  }
  function renderCadTarget(meshData,pose,opts={}){
    const meshes=Array.isArray(meshData?.meshes)?meshData.meshes:(Array.isArray(meshData)?meshData:[]);
    if(!meshes.length||!pose||!Array.isArray(pose.position)||pose.position.length<3){
      clearCadTarget(true);
      return;
    }
    const mode=opts.mode||'heatmap';
    const meshKey=String(opts.meshKey||meshes.length);
    if(!cadTargetState||cadTargetState.meshKey!==meshKey){
      clear(cadTargetGroup);
      const root=new THREE.Group();
      const fillMat=new THREE.MeshStandardMaterial({
        color:0xe2f5ff,
        metalness:0.12,
        roughness:0.42,
        transparent:true,
        opacity:0.24,
        depthWrite:false,
        side:THREE.DoubleSide,
        polygonOffset:true,
        polygonOffsetFactor:-1,
        polygonOffsetUnits:-1,
      });
      const edgeMat=new THREE.LineBasicMaterial({
        color:0xf8fafc,
        transparent:true,
        opacity:0.72,
        depthTest:false,
      });
      const fillMeshes=[];
      const edgeLines=[];
      for(const m of meshes){
        if(!Array.isArray(m.positions)||m.positions.length<9)continue;
        const geo=new THREE.BufferGeometry();
        geo.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));
        if(Array.isArray(m.indices)&&m.indices.length)geo.setIndex(m.indices);
        geo.computeVertexNormals();
        const fm=new THREE.Mesh(geo,fillMat);
        fm.renderOrder=8;
        root.add(fm);
        fillMeshes.push(fm);
        const eGeo=new THREE.EdgesGeometry(geo,22);
        const el=new THREE.LineSegments(eGeo,edgeMat);
        el.renderOrder=12;
        root.add(el);
        edgeLines.push(el);
      }
      cadTargetGroup.add(root);
      cadTargetState={meshKey,root,fillMat,edgeMat,fillMeshes,edgeLines};
    }
    const st=cadTargetState;
    st.root.position.set(Number(pose.position[0])||0,Number(pose.position[1])||0,Number(pose.position[2])||0);
    st.root.rotation.set(0,0,(Number(pose.yaw_degrees)||0)*Math.PI/180);
    if(mode==='heatmap'){
      st.fillMat.color.setHex(0xe2f5ff);
      st.fillMat.opacity=0.22;
      st.fillMeshes.forEach(m=>{m.visible=true;});
      st.edgeMat.color.setHex(0xf8fafc);
      st.edgeMat.opacity=0.72;
      st.edgeMat.depthTest=false;
      st.edgeLines.forEach(l=>{l.visible=true;l.renderOrder=12;});
      setStockTranslucent(false);
    }else if(mode==='uncut'){
      st.fillMat.color.setHex(0x7dd3fc);
      st.fillMat.opacity=0.38;
      st.fillMeshes.forEach(m=>{m.visible=true;});
      st.edgeMat.color.setHex(0xe0f2fe);
      st.edgeMat.opacity=0.82;
      st.edgeMat.depthTest=false;
      st.edgeLines.forEach(l=>{l.visible=true;l.renderOrder=12;});
      setStockTranslucent(true);
    }else{
      st.fillMeshes.forEach(m=>{m.visible=false;});
      st.edgeMat.color.setHex(0x7dd3fc);
      st.edgeMat.opacity=0.30;
      st.edgeMat.depthTest=true;
      st.edgeLines.forEach(l=>{l.visible=true;l.renderOrder=9;});
      setStockTranslucent(false);
    }
    st.fillMat.needsUpdate=true;
    st.edgeMat.needsUpdate=true;
    if(camera)render();
  }
  function clearDexelStock(shouldRender=true){
    if(flipAnimFrame){cancelAnimationFrame(flipAnimFrame);flipAnimFrame=null;}
    clear(dexelGroup);
    dexelState=null;
    if(stockGroup)stockGroup.visible=true;
    if(shouldRender&&camera)render();
  }
  function renderDexelStock(grid,opts={}){
    const heights=opts.heights||grid?.heights_mm||grid?.heights||grid?.top_z;
    const bottomHeights=opts.bottomHeights||grid?.bottom_z||null;
    const nx=grid?.nx|0,ny=grid?.ny|0;
    const stockSize=grid?.stock_size_mm||grid?.stock_size||setup?.stock?.size;
    const stockPose=grid?.stock_pose||setup?.stock?.pose;
    if(!nx||!ny||!heights||heights.length<nx*ny||!Array.isArray(stockSize)||!stockPose)return;
    const [sx,sy,sz]=stockSize;
    const mode=opts.mode||'material';
    const cadDiff=opts.cadDiff||opts.cad_diff||null;
    const mask=mode==='heatmap'?decodeMask(cadDiff?.mask,nx*ny):null;
    const deviations=mode==='heatmap'?(cadDiff?.deviations_mm||cadDiff?.deviations||null):null;
    const halfX=sx*0.5,halfY=sy*0.5;
    const stepX=nx>1?sx/(nx-1):0,stepY=ny>1?sy/(ny-1):0;

    // Reuse geometry buffers when grid dimensions match so snapshot scrubbing runs at 60fps.
    let state=dexelState;
    if(!state||state.nx!==nx||state.ny!==ny||state.sx!==sx||state.sy!==sy||state.sz!==sz){
      clear(dexelGroup);
      const root=new THREE.Group();
      dexelGroup.add(root);

      const topCount=nx*ny;
      const topPos=new Float32Array(topCount*3);
      const topCol=new Float32Array(topCount*3);
      for(let iy=0;iy<ny;iy++){
        const py=ny>1?-halfY+iy*stepY:0;
        const rowOff=iy*nx;
        for(let ix=0;ix<nx;ix++){
          const idx=rowOff+ix;
          topPos[idx*3]=nx>1?-halfX+ix*stepX:0;
          topPos[idx*3+1]=py;
          topPos[idx*3+2]=sz;
        }
      }
      const quadCount=Math.max(0,(nx-1)*(ny-1));
      const topIdx=new Uint32Array(quadCount*6);
      let p=0;
      for(let iy=0;iy<ny-1;iy++){
        const r0=iy*nx,r1=(iy+1)*nx;
        for(let ix=0;ix<nx-1;ix++){
          const a=r0+ix,b=a+1,c=r1+ix,d=c+1;
          topIdx[p++]=a;topIdx[p++]=b;topIdx[p++]=d;
          topIdx[p++]=a;topIdx[p++]=d;topIdx[p++]=c;
        }
      }
      const topGeo=new THREE.BufferGeometry();
      topGeo.setAttribute('position',new THREE.BufferAttribute(topPos,3));
      topGeo.setAttribute('color',new THREE.BufferAttribute(topCol,3));
      topGeo.setIndex(new THREE.BufferAttribute(topIdx,1));
      const topMat=new THREE.MeshStandardMaterial({vertexColors:true,metalness:.36,roughness:.38,side:THREE.DoubleSide});
      const topMesh=new THREE.Mesh(topGeo,topMat);
      root.add(topMesh);

      // 4 solid outer walls + bottom face with independent vertices for crisp machined corners.
      const wallVertCount=2*(nx+nx+ny+ny)+4;
      const wallPos=new Float32Array(wallVertCount*3);
      const wallCol=new Float32Array(wallVertCount*3);
      const wallQuadCount=Math.max(0,(nx-1)*2+(ny-1)*2)+1;
      const wallIdx=new Uint32Array(wallQuadCount*6);
      let vOff=0,iOff=0;
      const addStrip=(count,flip)=>{
        const base=vOff;
        for(let k=0;k<count-1;k++){
          const b0=base+k*2,t0=b0+1,b1=b0+2,t1=b0+3;
          if(!flip){
            wallIdx[iOff++]=b0;wallIdx[iOff++]=b1;wallIdx[iOff++]=t1;
            wallIdx[iOff++]=b0;wallIdx[iOff++]=t1;wallIdx[iOff++]=t0;
          }else{
            wallIdx[iOff++]=b0;wallIdx[iOff++]=t1;wallIdx[iOff++]=b1;
            wallIdx[iOff++]=b0;wallIdx[iOff++]=t0;wallIdx[iOff++]=t1;
          }
        }
        vOff+=count*2;
        return base;
      };
      const frontBase=addStrip(nx,false);
      const backBase=addStrip(nx,true);
      const rightBase=addStrip(ny,false);
      const leftBase=addStrip(ny,true);
      const botBase=vOff;
      wallPos.set([-halfX,-halfY,0, halfX,-halfY,0, -halfX,halfY,0, halfX,halfY,0],botBase*3);
      for(let k=0;k<4;k++){wallCol[(botBase+k)*3]=0.45;wallCol[(botBase+k)*3+1]=0.48;wallCol[(botBase+k)*3+2]=0.52;}
      wallIdx[iOff++]=botBase;wallIdx[iOff++]=botBase+3;wallIdx[iOff++]=botBase+1;
      wallIdx[iOff++]=botBase;wallIdx[iOff++]=botBase+2;wallIdx[iOff++]=botBase+3;

      const wallGeo=new THREE.BufferGeometry();
      wallGeo.setAttribute('position',new THREE.BufferAttribute(wallPos,3));
      wallGeo.setAttribute('color',new THREE.BufferAttribute(wallCol,3));
      wallGeo.setIndex(new THREE.BufferAttribute(wallIdx,1));
      const wallMat=new THREE.MeshStandardMaterial({vertexColors:true,metalness:.42,roughness:.44,side:THREE.DoubleSide});
      const wallMesh=new THREE.Mesh(wallGeo,wallMat);
      root.add(wallMesh);

      // Subtle original stock boundary wireframe so removed volume reads immediately.
      const wireBox=new THREE.BoxGeometry(sx,sy,sz);
      const wire=new THREE.LineSegments(new THREE.EdgesGeometry(wireBox),new THREE.LineBasicMaterial({color:0xff8a36,transparent:true,opacity:.26}));
      wireBox.dispose();
      wire.position.set(0,0,sz*0.5);
      root.add(wire);

      state={nx,ny,sx,sy,sz,root,topGeo,topMat,topPos,topCol,wallGeo,wallPos,wallCol,frontBase,backBase,rightBase,leftBase};
      dexelState=state;
    }

    state.root.position.set(...stockPose.position);
    state.root.rotation.set(0,0,(stockPose.yaw_degrees||0)*Math.PI/180);
    state.topMat.metalness=mode==='heatmap'?.14:(mode==='force'?.24:.38);
    state.topMat.roughness=mode==='heatmap'?.54:(mode==='force'?.46:.36);

    const {topPos,topCol,wallPos,wallCol,frontBase,backBase,rightBase,leftBase}=state;
    const maxDepthRef=Math.max(sz*0.65,2.5);
    const invDx=stepX>0?1/stepX:0,invDy=stepY>0?1/stepY:0;

    for(let iy=0;iy<ny;iy++){
      const rowOff=iy*nx;
      const grain=((iy&3)-1.5)*0.008;
      for(let ix=0;ix<nx;ix++){
        const idx=rowOff+ix;
        const h=Math.max(0,Math.min(sz,Number(heights[idx])||0));
        const btm=bottomHeights?Math.max(0,Math.min(sz,Number(bottomHeights[idx])||0)):0;
        const throughCut=bottomHeights?(h-btm<=0.04):(h<=0.02);
        topPos[idx*3+2]=throughCut?0.05:h;
        let r,g,b;
        if(mask){
          const cls=mask[idx];
          if(cls===1){r=0.133;g=0.773;b=0.369;}        // Emerald in-tolerance (#22c55e)
          else if(cls===2){
            const dev=deviations?Math.min(1,Math.abs(Number(deviations[idx])||0)/0.5):0.5;
            r=0.94+0.05*dev;g=0.22-0.12*dev;b=0.25-0.06*dev; // Glowing crimson gouge (#ef4444)
          }else if(cls===3){
            const dev=deviations?Math.min(1,Math.abs(Number(deviations[idx])||0)/1.5):0.5;
            r=0.18+0.08*(1-dev);g=0.45+0.12*(1-dev);b=0.96;   // Electric cobalt uncut (#3b82f6)
          }else{r=0.294;g=0.333;b=0.388;}             // Neutral slate outside CAD (#4b5563)
        }else if(throughCut){
          // Through-cut breakthrough / carrier hat removed
          r=0.09;g=0.10;b=0.12;
        }else if(bottomHeights&&btm>0.05){
          // Op 2 freed part surface (underside already machined in Op 1)
          const thickRatio=Math.min(1,(h-btm)/Math.max(sz,1));
          r=0.28+0.34*thickRatio;
          g=0.72+0.12*thickRatio;
          b=0.68+0.18*thickRatio;
        }else{
          const cutDepth=sz-h;
          if(cutDepth<=0.03){
            // Brushed raw billet aluminum top
            r=0.839+grain;g=0.863+grain;b=0.886+grain;
          }else{
            const hL=ix>0?heights[idx-1]:h,hR=ix<nx-1?heights[idx+1]:h;
            const hD=iy>0?heights[idx-nx]:h,hU=iy<ny-1?heights[idx+nx]:h;
            const slope=Math.hypot((hR-hL)*0.5*invDx,(hU-hD)*0.5*invDy);
            const t=Math.min(1,cutDepth/maxDepthRef);
            // Warm anodized amber -> machined steel contrast by cut depth
            r=0.949*(1-t)+0.608*t;
            g=0.651*(1-t)+0.698*t;
            b=0.353*(1-t)+0.784*t;
            if(slope>0.4){
              const shade=Math.min(0.28,(slope-0.4)*0.18);
              r*=1-shade;g*=1-shade*0.85;b*=1-shade*0.65;
            }
          }
          if(mode==='force'){
            // Slightly dim billet so the luminous force toolpath trail stands out sharply.
            r*=0.62;g*=0.64;b*=0.68;
          }
        }
        topCol[idx*3]=r;topCol[idx*3+1]=g;topCol[idx*3+2]=b;
      }
    }

    const setWallPair=(base,k,x,y,h,btm,topR,topG,topB)=>{
      const bIdx=(base+k*2)*3,tIdx=bIdx+3;
      const zBot=btm>0&&h>btm?btm:0;
      const zTop=h>zBot?h:zBot;
      wallPos[bIdx]=x;wallPos[bIdx+1]=y;wallPos[bIdx+2]=zBot;
      wallPos[tIdx]=x;wallPos[tIdx+1]=y;wallPos[tIdx+2]=zTop;
      wallCol[bIdx]=0.52;wallCol[bIdx+1]=0.55;wallCol[bIdx+2]=0.59;
      wallCol[tIdx]=topR;wallCol[tIdx+1]=topG;wallCol[tIdx+2]=topB;
    };
    for(let ix=0;ix<nx;ix++){
      const px=nx>1?-halfX+ix*stepX:0;
      const iF=ix,iB=(ny-1)*nx+ix;
      const bF=bottomHeights?Number(bottomHeights[iF])||0:0;
      const bB=bottomHeights?Number(bottomHeights[iB])||0:0;
      setWallPair(frontBase,ix,px,-halfY,topPos[iF*3+2],bF,0.74,0.77,0.80);
      setWallPair(backBase,ix,px,halfY,topPos[iB*3+2],bB,0.70,0.73,0.77);
    }
    for(let iy=0;iy<ny;iy++){
      const py=ny>1?-halfY+iy*stepY:0;
      const iR=iy*nx+(nx-1),iL=iy*nx;
      const bR=bottomHeights?Number(bottomHeights[iR])||0:0;
      const bL=bottomHeights?Number(bottomHeights[iL])||0:0;
      setWallPair(rightBase,iy,halfX,py,topPos[iR*3+2],bR,0.72,0.75,0.79);
      setWallPair(leftBase,iy,-halfX,py,topPos[iL*3+2],bL,0.68,0.71,0.75);
    }

    state.topGeo.attributes.position.needsUpdate=true;
    state.topGeo.attributes.color.needsUpdate=true;
    state.topGeo.computeVertexNormals();
    state.topGeo.computeBoundingSphere();
    state.wallGeo.attributes.position.needsUpdate=true;
    state.wallGeo.attributes.color.needsUpdate=true;
    state.wallGeo.computeVertexNormals();
    state.wallGeo.computeBoundingSphere();

    if(stockGroup)stockGroup.visible=false;
    if(camera)render();
  }
  function animateStockFlip(axis='X',onMidpoint){
    if(flipAnimFrame){cancelAnimationFrame(flipAnimFrame);flipAnimFrame=null;}
    if(!dexelState){onMidpoint?.();return;}
    const root=dexelState.root;
    const basePos=root.position.clone();
    const baseYaw=root.rotation.z;
    const halfZ=dexelState.sz*0.5;
    const duration=680;
    const startTime=performance.now();
    let swapped=false;
    const step=now=>{
      const t=Math.min(1,(now-startTime)/duration);
      const eased=t<0.5?2*t*t:1-Math.pow(-2*t+2,2)/2;
      const angle=eased*Math.PI;
      if(!swapped&&t>=0.5){
        swapped=true;
        onMidpoint?.();
      }
      if(!dexelState){flipAnimFrame=null;return;}
      const lift=Math.sin(eased*Math.PI)*Math.max(24,dexelState.sz*1.3);
      dexelState.root.position.set(basePos.x,basePos.y,basePos.z+lift);
      const remAngle=t<0.5?angle:(angle-Math.PI);
      if(String(axis).toUpperCase()==='Y'){
        dexelState.root.rotation.set(0,remAngle,baseYaw);
      }else{
        dexelState.root.rotation.set(remAngle,0,baseYaw);
      }
      if(camera)render();
      if(t<1){
        flipAnimFrame=requestAnimationFrame(step);
      }else{
        flipAnimFrame=null;
        dexelState.root.position.copy(basePos);
        dexelState.root.rotation.set(0,0,baseYaw);
        if(camera)render();
      }
    };
    flipAnimFrame=requestAnimationFrame(step);
  }
  function moveEndpoints(m){
    const s=m?.start_plate_mm||m?.start_plate;
    const e=m?.end_plate_mm||m?.end_plate;
    if(!Array.isArray(s)||s.length<3||!Array.isArray(e)||e.length<3)return null;
    return [s,e];
  }
  function forceColorRamp(m,refForce){
    const force=Number(m?.cutting_force_n)||0;
    const denom=Math.max(40,Number(refForce)||130);
    // Physical force scale: emerald (<= 25% ref) -> amber (~55% ref) -> crimson (>= 90% ref).
    const t=Math.max(0,Math.min(1,(force-8)/(denom-8)));
    if(t<=0.5){
      const k=t*2;
      return [0.16+(0.961-0.16)*k, 0.86+(0.620-0.86)*k, 0.56+(0.043-0.56)*k];
    }
    const k=(t-0.5)*2;
    return [0.961+(0.95-0.961)*k, 0.620+(0.22-0.620)*k, 0.043+(0.22-0.043)*k];
  }
  function clearForceToolpath(shouldRender=true){
    clear(forceGroup);
    clear(highlightGroup);
    forceMoveStats=[];
    highlightedMoveIndex=-1;
    if(shouldRender&&camera)render();
  }
  function highlightForceMove(index,shouldRender=true){
    clear(highlightGroup);
    highlightedMoveIndex=index;
    if(index==null||index<0||index>=forceMoveStats.length){
      if(shouldRender&&camera)render();
      return;
    }
    const pts=moveEndpoints(forceMoveStats[index]);
    if(!pts){if(shouldRender&&camera)render();return;}
    const a=new THREE.Vector3(pts[0][0],pts[0][1],pts[0][2]+0.45);
    const b=new THREE.Vector3(pts[1][0],pts[1][1],pts[1][2]+0.45);
    const dir=b.clone().sub(a);
    const len=dir.length();
    if(len>0.01){
      const tubeGeo=new THREE.CylinderGeometry(0.65,0.65,len,10);
      const tubeMat=new THREE.MeshBasicMaterial({color:0x75f4ff,transparent:true,opacity:0.96,depthTest:false});
      const tube=new THREE.Mesh(tubeGeo,tubeMat);
      tube.position.copy(a).add(b).multiplyScalar(0.5);
      tube.quaternion.setFromUnitVectors(new THREE.Vector3(0,1,0),dir.normalize());
      tube.renderOrder=20;
      highlightGroup.add(tube);
    }
    const dotGeo=new THREE.SphereGeometry(1.35,14,10);
    const dotMat=new THREE.MeshBasicMaterial({color:0xffffff,depthTest:false});
    const d1=new THREE.Mesh(dotGeo,dotMat);d1.position.copy(a);d1.renderOrder=21;
    const d2=new THREE.Mesh(dotGeo,dotMat);d2.position.copy(b);d2.renderOrder=21;
    highlightGroup.add(d1,d2);
    if(shouldRender&&camera)render();
  }
  function renderForceToolpath(moveStats,opts={}){
    clear(forceGroup);
    forceMoveStats=Array.isArray(moveStats)?moveStats:[];
    if(!forceMoveStats.length){
      clear(highlightGroup);
      highlightedMoveIndex=-1;
      if(camera)render();
      return;
    }
    const refForce=Number(opts.referenceForceN)>0?Number(opts.referenceForceN):Math.max(120,...forceMoveStats.map(m=>Number(m?.cutting_force_n)||0));
    const upTo=typeof opts.upToIndex==='number'?opts.upToIndex:forceMoveStats.length-1;
    const positions=[],colors=[];
    for(let i=0;i<forceMoveStats.length;i++){
      const m=forceMoveStats[i];
      const pts=moveEndpoints(m);
      if(!pts)continue;
      const [s,e]=pts;
      positions.push(s[0],s[1],s[2]+0.35,e[0],e[1],e[2]+0.35);
      if(i<=upTo){
        const [r,g,b]=forceColorRamp(m,refForce);
        colors.push(r,g,b,r,g,b);
      }else{
        colors.push(0.24,0.28,0.34,0.24,0.28,0.34);
      }
    }
    if(positions.length){
      const geo=new THREE.BufferGeometry();
      geo.setAttribute('position',new THREE.Float32BufferAttribute(positions,3));
      geo.setAttribute('color',new THREE.Float32BufferAttribute(colors,3));
      const lines=new THREE.LineSegments(geo,new THREE.LineBasicMaterial({vertexColors:true,transparent:true,opacity:opts.opacity??0.95,depthTest:false}));
      lines.renderOrder=12;
      forceGroup.add(lines);
    }
    forceGroup.visible=opts.visible!==false;
    if(typeof opts.highlightIndex==='number'){
      highlightForceMove(opts.highlightIndex,false);
    }else if(highlightedMoveIndex>=0&&highlightedMoveIndex<forceMoveStats.length){
      highlightForceMove(highlightedMoveIndex,false);
    }else{
      clear(highlightGroup);
      highlightedMoveIndex=-1;
    }
    if(camera)render();
  }
  function surfaceElevationColor(t,outColor){
    const stops=[
      [0.00,[52,110,224]],
      [0.33,[24,192,172]],
      [0.67,[252,182,42]],
      [1.00,[250,96,96]],
    ];
    const clamped=Number.isFinite(t)?Math.max(0,Math.min(1,t)):0.5;
    let r=250,g=96,b=96;
    for(let i=0;i<stops.length-1;i++){
      const [t0,c0]=stops[i],[t1,c1]=stops[i+1];
      if(clamped>=t0&&clamped<=t1){
        const f=(clamped-t0)/(t1-t0);
        r=c0[0]+(c1[0]-c0[0])*f;
        g=c0[1]+(c1[1]-c0[1])*f;
        b=c0[2]+(c1[2]-c0[2])*f;
        break;
      }
    }
    outColor.setRGB(r/255,g/255,b/255,THREE.SRGBColorSpace);
    return outColor;
  }
  function clearSurfaceMapOverlay(shouldRender=true){
    clear(surfaceMapGroup);
    if(shouldRender&&camera)render();
  }
  function renderSurfaceMapOverlay(grid,opts={}){
    clear(surfaceMapGroup);
    if(!grid||!Array.isArray(grid.z_mm)||opts.visible===false||!setup?.stock){
      if(camera)render();
      return;
    }
    const ny=grid.ny||grid.z_mm.length;
    const nx=grid.nx||(grid.z_mm[0]?.length||0);
    const stockPos=setup.stock.pose?.position;
    const stockSize=setup.stock.size;
    if(ny<2||nx<2||!Array.isArray(stockPos)||stockPos.length<3||!Array.isArray(stockSize)||stockSize.length<3){
      if(camera)render();
      return;
    }

    let minZ=Infinity,maxZ=-Infinity,sumZ=0,countZ=0;
    for(let row=0;row<ny;row++){
      const zRow=grid.z_mm[row]||[];
      for(let col=0;col<nx;col++){
        const z=Number(zRow[col]);
        if(!Number.isFinite(z))continue;
        if(z<minZ)minZ=z;
        if(z>maxZ)maxZ=z;
        sumZ+=z;
        countZ++;
      }
    }
    if(!countZ){if(camera)render();return;}
    const fallbackZ=sumZ/countZ;
    if(Number.isFinite(grid.min_z_mm)&&grid.min_z_mm<minZ)minZ=grid.min_z_mm;
    if(Number.isFinite(grid.max_z_mm)&&grid.max_z_mm>maxZ)maxZ=grid.max_z_mm;
    const span=Math.max(maxZ-minZ,1e-6);

    const exaggeration=Number(opts.exaggeration)>0?Number(opts.exaggeration):5;
    const aabb=stockPlateAABB();
    const originX=Number.isFinite(grid.origin_x_mm)?grid.origin_x_mm:0;
    const originY=Number.isFinite(grid.origin_y_mm)?grid.origin_y_mm:0;
    const spanX=aabb?aabb.sizeX:stockSize[0];
    const spanY=aabb?aabb.sizeY:stockSize[1];
    const widthX=Number.isFinite(grid.width_x_mm)&&grid.width_x_mm>0?grid.width_x_mm:spanX;
    const heightY=Number.isFinite(grid.height_y_mm)&&grid.height_y_mm>0?grid.height_y_mm:spanY;
    const dx=widthX/(nx-1);
    const dy=heightY/(ny-1);
    const centeredOrigin=originX<0||originY<0;
    const probedOrigin=setup.work_origin_probed&&Array.isArray(setup.work_origin?.position)?setup.work_origin.position:null;
    const baseX=probedOrigin?probedOrigin[0]:(aabb?(centeredOrigin?aabb.centerX:aabb.minX):(stockPos[0]-(centeredOrigin?0:spanX*0.5)));
    const baseY=probedOrigin?probedOrigin[1]:(aabb?(centeredOrigin?aabb.centerY:aabb.minY):(stockPos[1]-(centeredOrigin?0:spanY*0.5)));
    const woYawRad=(Number(setup.work_origin?.yaw_degrees)||0)*Math.PI/180;
    const cosY=Math.cos(woYawRad),sinY=Math.sin(woYawRad);
    const topZ=aabb?aabb.topZ:(stockPos[2]+stockSize[2]);

    const vertCount=nx*ny;
    const positions=new Float32Array(vertCount*3);
    const colors=new Float32Array(vertCount*3);
    const tmpColor=new THREE.Color();

    for(let row=0;row<ny;row++){
      const zRow=grid.z_mm[row]||[];
      const ly=originY+row*dy;
      const rowOff=row*nx;
      for(let col=0;col<nx;col++){
        const idx=rowOff+col;
        const lx=originX+col*dx;
        const px=baseX+cosY*lx-sinY*ly;
        const py=baseY+sinY*lx+cosY*ly;
        const rawZ=Number(zRow[col]);
        const z=Number.isFinite(rawZ)?rawZ:fallbackZ;
        const pz=topZ+0.4+(z-minZ)*exaggeration;
        positions[idx*3]=px;
        positions[idx*3+1]=py;
        positions[idx*3+2]=pz;
        const t=(z-minZ)/span;
        surfaceElevationColor(t,tmpColor);
        colors[idx*3]=tmpColor.r;
        colors[idx*3+1]=tmpColor.g;
        colors[idx*3+2]=tmpColor.b;
      }
    }

    const triCount=(nx-1)*(ny-1)*2;
    const indices=new Uint32Array(triCount*3);
    let p=0;
    for(let row=0;row<ny-1;row++){
      const r0=row*nx,r1=(row+1)*nx;
      for(let col=0;col<nx-1;col++){
        const a=r0+col,b=a+1,c=r1+col,d=c+1;
        indices[p++]=a;indices[p++]=b;indices[p++]=d;
        indices[p++]=a;indices[p++]=d;indices[p++]=c;
      }
    }

    const geo=new THREE.BufferGeometry();
    geo.setAttribute('position',new THREE.BufferAttribute(positions,3));
    geo.setAttribute('color',new THREE.BufferAttribute(colors,3));
    geo.setIndex(new THREE.BufferAttribute(indices,1));
    geo.computeVertexNormals();
    geo.computeBoundingSphere();

    const meshMat=new THREE.MeshStandardMaterial({
      vertexColors:true,
      roughness:0.35,
      metalness:0.05,
      side:THREE.DoubleSide,
      transparent:true,
      opacity:0.95,
    });
    const mesh=new THREE.Mesh(geo,meshMat);

    // Translucent vertical perimeter skirts from stockTopZ up to relief edges for unmistakable 3D height reading.
    const skirtPositions=[];
    const skirtColors=[];
    const skirtBaseZ=topZ+0.05;
    const pushSkirtStrip=edgeIndices=>{
      for(let k=0;k<edgeIndices.length-1;k++){
        const i0=edgeIndices[k],i1=edgeIndices[k+1];
        const x0=positions[i0*3],y0=positions[i0*3+1],z0=positions[i0*3+2];
        const x1=positions[i1*3],y1=positions[i1*3+1],z1=positions[i1*3+2];
        const r0=colors[i0*3],g0=colors[i0*3+1],b0=colors[i0*3+2];
        const r1=colors[i1*3],g1=colors[i1*3+1],b1=colors[i1*3+2];
        skirtPositions.push(
          x0,y0,skirtBaseZ, x1,y1,skirtBaseZ, x1,y1,z1,
          x0,y0,skirtBaseZ, x1,y1,z1, x0,y0,z0
        );
        skirtColors.push(
          r0*0.65,g0*0.65,b0*0.65, r1*0.65,g1*0.65,b1*0.65, r1,g1,b1,
          r0*0.65,g0*0.65,b0*0.65, r1,g1,b1, r0,g0,b0
        );
      }
    };
    const southEdge=[],northEdge=[],westEdge=[],eastEdge=[];
    for(let col=0;col<nx;col++){
      southEdge.push(col);
      northEdge.push((ny-1)*nx+col);
    }
    for(let row=0;row<ny;row++){
      westEdge.push(row*nx);
      eastEdge.push(row*nx+(nx-1));
    }
    pushSkirtStrip(southEdge);
    pushSkirtStrip(northEdge);
    pushSkirtStrip(westEdge);
    pushSkirtStrip(eastEdge);
    const skirtGeo=new THREE.BufferGeometry();
    skirtGeo.setAttribute('position',new THREE.Float32BufferAttribute(skirtPositions,3));
    skirtGeo.setAttribute('color',new THREE.Float32BufferAttribute(skirtColors,3));
    const skirtMat=new THREE.MeshBasicMaterial({
      vertexColors:true,
      transparent:true,
      opacity:0.46,
      side:THREE.DoubleSide,
    });
    const skirtMesh=new THREE.Mesh(skirtGeo,skirtMat);

    // Crisp grid wireframe over displaced vertices at z + 0.08 so surface slope reads clearly.
    const lineSegCount=ny*(nx-1)+nx*(ny-1);
    const wirePos=new Float32Array(lineSegCount*6);
    let wOff=0;
    const pushSeg=(i0,i1)=>{
      wirePos[wOff++]=positions[i0*3];
      wirePos[wOff++]=positions[i0*3+1];
      wirePos[wOff++]=positions[i0*3+2]+0.08;
      wirePos[wOff++]=positions[i1*3];
      wirePos[wOff++]=positions[i1*3+1];
      wirePos[wOff++]=positions[i1*3+2]+0.08;
    };
    for(let row=0;row<ny;row++){
      const r0=row*nx;
      for(let col=0;col<nx-1;col++)pushSeg(r0+col,r0+col+1);
    }
    for(let col=0;col<nx;col++){
      for(let row=0;row<ny-1;row++)pushSeg(row*nx+col,(row+1)*nx+col);
    }
    const wireGeo=new THREE.BufferGeometry();
    wireGeo.setAttribute('position',new THREE.BufferAttribute(wirePos,3));
    const wireMat=new THREE.LineBasicMaterial({color:0xf8fafc,transparent:true,opacity:0.52});
    const wire=new THREE.LineSegments(wireGeo,wireMat);

    const overlay=new THREE.Group();
    overlay.add(mesh,skirtMesh,wire);
    surfaceMapGroup.add(overlay);
    if(camera)render();
  }
  function clearSurfaceGridPreview(){
    clear(surfaceGridPreviewGroup);
    if(camera)render();
  }
  function renderSurfaceGridPreview(spec,visible=true,opts={}){
    clear(surfaceGridPreviewGroup);
    if(!visible||!spec||!setup){if(camera)render();return;}
    const nx=Math.max(2,Math.min(25,Math.round(Number(spec.nx)||0)));
    const ny=Math.max(2,Math.min(25,Math.round(Number(spec.ny)||0)));
    const ox=Number(spec.origin_x_mm);
    const oy=Number(spec.origin_y_mm);
    const wx=Number(spec.width_x_mm);
    const hy=Number(spec.height_y_mm);
    if(!Number.isFinite(ox)||!Number.isFinite(oy)||!(wx>0)||!(hy>0)){if(camera)render();return;}
    const aabb=stockPlateAABB();
    const wOrigin=setup.work_origin?.position;
    const centeredOrigin=ox<0||oy<0;
    const probedOrigin=setup.work_origin_probed&&Array.isArray(wOrigin)?wOrigin:null;
    const baseX=probedOrigin?probedOrigin[0]:(aabb?(centeredOrigin?aabb.centerX:aabb.minX):(Array.isArray(wOrigin)?wOrigin[0]:0));
    const baseY=probedOrigin?probedOrigin[1]:(aabb?(centeredOrigin?aabb.centerY:aabb.minY):(Array.isArray(wOrigin)?wOrigin[1]:0));
    const woYawRad=(Number(setup.work_origin?.yaw_degrees)||0)*Math.PI/180;
    const cosY=Math.cos(woYawRad),sinY=Math.sin(woYawRad);
    const zPlane=(aabb?aabb.topZ:(setup.plate?.size?.[2]??17.8))+1.2;
    const dx=wx/(nx-1),dy=hy/(ny-1);
    const pathPts=[];
    const outsidePts=[];
    const insideColor=opts.wcsProbed===false?0xf59e0b:0x38bdf8;
    const insideMat=new THREE.MeshBasicMaterial({color:insideColor,depthTest:false});
    const haloMat=new THREE.MeshBasicMaterial({color:0x091015,transparent:true,opacity:0.88,side:THREE.DoubleSide,depthTest:false});
    const outsideMat=new THREE.MeshBasicMaterial({color:0xff3b3b,depthTest:false});
    const outsideRingMat=new THREE.MeshBasicMaterial({color:0xff3b3b,side:THREE.DoubleSide,depthTest:false});
    const startMat=new THREE.MeshBasicMaterial({color:0xff8a36,side:THREE.DoubleSide,depthTest:false});
    const insideGeo=new THREE.SphereGeometry(2.2,16,12);
    const haloGeo=new THREE.RingGeometry(2.6,3.6,20);
    const outsideGeo=new THREE.SphereGeometry(3.2,16,12);
    const outsideRingGeo=new THREE.RingGeometry(4.0,5.2,24);
    const startRingGeo=new THREE.RingGeometry(3.5,4.6,24);
    for(let row=0;row<ny;row++){
      const ly=oy+row*dy;
      const forward=row%2===0;
      for(let step=0;step<nx;step++){
        const col=forward?step:(nx-1-step);
        const lx=ox+col*dx;
        const px=baseX+cosY*lx-sinY*ly;
        const py=baseY+sinY*lx+cosY*ly;
        pathPts.push(new THREE.Vector3(px,py,zPlane));
        const inStock=!aabb||pointInsideStockXY(px,py,aabb);
        if(inStock){
          const halo=new THREE.Mesh(haloGeo,haloMat);
          halo.position.set(px,py,zPlane-0.1);
          halo.renderOrder=14;
          surfaceGridPreviewGroup.add(halo);
          const dot=new THREE.Mesh(insideGeo,insideMat);
          dot.position.set(px,py,zPlane+0.2);
          dot.renderOrder=16;
          surfaceGridPreviewGroup.add(dot);
        }else{
          outsidePts.push([px,py]);
          const dot=new THREE.Mesh(outsideGeo,outsideMat);
          dot.position.set(px,py,zPlane+0.3);
          dot.renderOrder=17;
          surfaceGridPreviewGroup.add(dot);
          const outerRing=new THREE.Mesh(outsideRingGeo,outsideRingMat);
          outerRing.position.set(px,py,zPlane+0.25);
          outerRing.renderOrder=16;
          surfaceGridPreviewGroup.add(outerRing);
        }
        if(row===0&&col===0){
          const ring=new THREE.Mesh(startRingGeo,startMat);
          ring.position.set(px,py,zPlane+0.35);
          ring.renderOrder=18;
          surfaceGridPreviewGroup.add(ring);
        }
      }
    }
    if(outsidePts.length){
      let oMinX=Infinity,oMaxX=-Infinity,oMinY=Infinity,oMaxY=-Infinity;
      for(const [oxp,oyp] of outsidePts){
        if(oxp<oMinX)oMinX=oxp;
        if(oxp>oMaxX)oMaxX=oxp;
        if(oyp<oMinY)oMinY=oyp;
        if(oyp>oMaxY)oMaxY=oyp;
      }
      const pad=4.5;
      const rx0=oMinX-pad,rx1=oMaxX+pad,ry0=oMinY-pad,ry1=oMaxY+pad;
      const stripGeo=new THREE.PlaneGeometry(Math.max(4,rx1-rx0),Math.max(4,ry1-ry0));
      const stripMat=new THREE.MeshBasicMaterial({color:0xff3b3b,transparent:true,opacity:0.16,side:THREE.DoubleSide,depthTest:false});
      const strip=new THREE.Mesh(stripGeo,stripMat);
      strip.position.set((rx0+rx1)*0.5,(ry0+ry1)*0.5,zPlane-0.2);
      strip.renderOrder=12;
      surfaceGridPreviewGroup.add(strip);
      const borderPts=[
        new THREE.Vector3(rx0,ry0,zPlane-0.15),
        new THREE.Vector3(rx1,ry0,zPlane-0.15),
        new THREE.Vector3(rx1,ry1,zPlane-0.15),
        new THREE.Vector3(rx0,ry1,zPlane-0.15),
      ];
      const borderGeo=new THREE.BufferGeometry().setFromPoints(borderPts);
      const borderMat=new THREE.LineBasicMaterial({color:0xff3b3b,transparent:true,opacity:0.88,depthTest:false});
      const border=new THREE.LineLoop(borderGeo,borderMat);
      border.renderOrder=13;
      surfaceGridPreviewGroup.add(border);
    }
    if(pathPts.length>=2){
      const pathColor=opts.wcsProbed===false?0xf59e0b:0x38bdf8;
      const pGeo=new THREE.BufferGeometry().setFromPoints(pathPts);
      const pMat=new THREE.LineBasicMaterial({color:pathColor,transparent:true,opacity:0.9,depthTest:false});
      const pathLine=new THREE.Line(pGeo,pMat);
      pathLine.renderOrder=15;
      surfaceGridPreviewGroup.add(pathLine);
    }
    if(camera)render();
  }
  function showModel(meshes){if(modelGroup){disposeObject(modelGroup);scene.remove(modelGroup);modelGroup=null}if(!meshes){world.visible=true;holeGroup.visible=true;planGroup.visible=true;fitGroup.visible=true;programGroup.visible=true;forceGroup.visible=true;highlightGroup.visible=true;spindleGroup.visible=true;dexelGroup.visible=true;cadTargetGroup.visible=true;surfaceMapGroup.visible=true;surfaceGridPreviewGroup.visible=true;if(setup)target.set(setup.plate.size[0]/2,setup.plate.size[1]/2,20);view(currentView);return}
    world.visible=false;holeGroup.visible=false;planGroup.visible=false;fitGroup.visible=false;programGroup.visible=false;forceGroup.visible=false;highlightGroup.visible=false;spindleGroup.visible=false;dexelGroup.visible=false;cadTargetGroup.visible=false;surfaceMapGroup.visible=false;surfaceGridPreviewGroup.visible=false;modelGroup=new THREE.Group();scene.add(modelGroup);
    for(const m of meshes){const g=new THREE.BufferGeometry();g.setAttribute('position',new THREE.Float32BufferAttribute(m.positions,3));g.setIndex(m.indices);g.computeVertexNormals();const mesh=new THREE.Mesh(g,mat(m.color?new THREE.Color(...m.color):0x9baea3));modelGroup.add(mesh)}
    const bounds=new THREE.Box3().setFromObject(modelGroup);bounds.getCenter(target);view('perspective');const span=bounds.getSize(new THREE.Vector3()).length();camera.position.copy(target).add(new THREE.Vector3(.7,-.9,.8).multiplyScalar(span));controls.update();render();
  }
  function drawHoles(){clear(holeGroup);if(!setup)return;const used=new Map();for(const m of mountStatuses){if(!m.mounted)continue;for(const id of [...m.bolt_holes,...m.pin_holes])if(id)used.set(id,m.valid?0xff8a36:0xff8480)}
    for(const h of fixtures.holes){const color=used.get(h.id);if(!holeCallback&&!color)continue;const ring=new THREE.Mesh(new THREE.RingGeometry(color?3.5:2.8,color?4.4:3.3,24),new THREE.MeshBasicMaterial({color:color||0x8d8d92,transparent:true,opacity:color?1:.65,depthTest:false}));ring.position.set(h.position[0],h.position[1],setup.plate.size[2]+.2);holeGroup.add(ring)}
  }
  const raycaster=new THREE.Raycaster();
  function pick(event){if(!setup||!holeCallback||modelGroup)return null;const rect=renderer.domElement.getBoundingClientRect();raycaster.setFromCamera(new THREE.Vector2((event.clientX-rect.left)/rect.width*2-1,1-(event.clientY-rect.top)/rect.height*2),camera);const point=new THREE.Vector3();if(!raycaster.ray.intersectPlane(new THREE.Plane(new THREE.Vector3(0,0,1),-setup.plate.size[2]),point))return null;let nearest=null,d=6;for(const h of fixtures.holes){const distance=Math.hypot(point.x-h.position[0],point.y-h.position[1]);if(distance<d){nearest=h;d=distance}}return nearest}
  function pickForceMove(event){
    if(!camera||holeCallback||modelGroup||!forceMoveStats.length||!forceGroup.visible)return null;
    const rect=renderer.domElement.getBoundingClientRect();
    if(!rect.width||!rect.height)return null;
    const mx=event.clientX-rect.left, my=event.clientY-rect.top;
    raycaster.setFromCamera(new THREE.Vector2((mx/rect.width)*2-1,1-(my/rect.height)*2),camera);
    let best=null, bestDist=15, bestDepth=Infinity;
    const va=new THREE.Vector3(), vb=new THREE.Vector3();
    for(let i=0;i<forceMoveStats.length;i++){
      const m=forceMoveStats[i];
      const pts=moveEndpoints(m);
      if(!pts)continue;
      va.set(pts[0][0],pts[0][1],pts[0][2]+0.35).project(camera);
      vb.set(pts[1][0],pts[1][1],pts[1][2]+0.35).project(camera);
      if((va.z<-1||va.z>1)&&(vb.z<-1||vb.z>1))continue;
      const ax=(va.x+1)*rect.width*0.5, ay=(1-va.y)*rect.height*0.5;
      const bx=(vb.x+1)*rect.width*0.5, by=(1-vb.y)*rect.height*0.5;
      const dx=bx-ax, dy=by-ay, lenSq=dx*dx+dy*dy;
      const t=lenSq>1e-6?Math.max(0,Math.min(1,((mx-ax)*dx+(my-ay)*dy)/lenSq)):0;
      const px=ax+t*dx, py=ay+t*dy;
      const dist=Math.hypot(mx-px,my-py);
      const depth=va.z+t*(vb.z-va.z);
      if(dist<bestDist||(Math.abs(dist-bestDist)<2&&depth<bestDepth)){
        bestDist=dist;
        bestDepth=depth;
        best={move:m,index:i,screenX:px,screenY:py};
      }
    }
    return best;
  }
  renderer.domElement.addEventListener('pointerdown',e=>{pointerStart=e.button===0?[e.clientX,e.clientY]:null});
  renderer.domElement.addEventListener('pointerup',e=>{
    if(!pointerStart||Math.hypot(e.clientX-pointerStart[0],e.clientY-pointerStart[1])>5){pointerStart=null;return;}
    pointerStart=null;
    const h=pick(e);
    if(h){holeCallback(h);return;}
    if(movePickCallback){
      const hit=pickForceMove(e);
      if(hit){
        highlightForceMove(hit.index);
        movePickCallback(hit.move,hit.index,{x:hit.screenX,y:hit.screenY});
      }
    }
  });
  renderer.domElement.addEventListener('pointermove',e=>{
    const h=pick(e);
    if(h){renderer.domElement.style.cursor='crosshair';renderer.domElement.title=`${h.id} · ${h.position[0]}, ${h.position[1]} mm`;return;}
    if(!holeCallback&&movePickCallback&&forceMoveStats.length&&forceGroup.visible){
      const hit=pickForceMove(e);
      renderer.domElement.style.cursor=hit?'pointer':'auto';
      renderer.domElement.title=hit?`Line ${hit.move.line} · ${(Number(hit.move.cutting_force_n)||0).toFixed(1)} N · ${(Number(hit.move.engagement_angle_deg)||0).toFixed(0)}°`:'';
      return;
    }
    renderer.domElement.style.cursor='auto';renderer.domElement.title='';
  });
  let cameraAnimFrame=null;
  function stopCameraMotion(){
    if(cameraAnimFrame){cancelAnimationFrame(cameraAnimFrame);cameraAnimFrame=null;}
  }
  renderer.domElement.addEventListener('pointerdown',stopCameraMotion);
  function stockFocusTarget(){
    const pos=setup?.stock?.pose?.position||[153,111,43.2];
    const sz=setup?.stock?.size||[120,80,20];
    return new THREE.Vector3(pos[0],pos[1],pos[2]+sz[2]*0.45);
  }
  function sphericalOffset(azDeg,elDeg,dist){
    const az=azDeg*Math.PI/180, el=elDeg*Math.PI/180;
    const rXY=dist*Math.cos(el);
    return new THREE.Vector3(rXY*Math.cos(az),rXY*Math.sin(az),dist*Math.sin(el));
  }
  function focusStock(opts={}){
    if(currentView!=='perspective'||!camera||!controls)return;
    stopCameraMotion();
    const tgt=opts.target?new THREE.Vector3(...opts.target):stockFocusTarget();
    const az=Number.isFinite(opts.azimuthDeg)?opts.azimuthDeg:-52;
    const el=Number.isFinite(opts.elevationDeg)?opts.elevationDeg:39;
    const dist=Number.isFinite(opts.distance)?opts.distance:225;
    const dur=Math.max(0,Number(opts.durationMs)||0);
    const orbitSpeed=Number(opts.orbitDegPerSec)||0;
    const endPos=tgt.clone().add(sphericalOffset(az,el,dist));
    if(dur<=0){
      controls.target.copy(tgt);
      camera.position.copy(endPos);
      controls.update();
      render();
      if(orbitSpeed)startOrbit(orbitSpeed,{target:[tgt.x,tgt.y,tgt.z],azimuthDeg:az,elevationDeg:el,distance:dist});
      return;
    }
    const startPos=camera.position.clone();
    const startTgt=controls.target.clone();
    const t0=performance.now();
    function step(now){
      const u=Math.min(1,(now-t0)/dur);
      const e=u<0.5?4*u*u*u:1-Math.pow(-2*u+2,3)/2;
      controls.target.lerpVectors(startTgt,tgt,e);
      camera.position.lerpVectors(startPos,endPos,e);
      controls.update();
      render();
      if(u<1){
        cameraAnimFrame=requestAnimationFrame(step);
      }else{
        cameraAnimFrame=null;
        if(orbitSpeed)startOrbit(orbitSpeed,{target:[tgt.x,tgt.y,tgt.z],azimuthDeg:az,elevationDeg:el,distance:dist});
      }
    }
    cameraAnimFrame=requestAnimationFrame(step);
  }
  function startOrbit(degPerSec=10,opts={}){
    if(currentView!=='perspective'||!camera||!controls)return;
    stopCameraMotion();
    const tgt=opts.target?new THREE.Vector3(...opts.target):controls.target.clone();
    const rel=camera.position.clone().sub(tgt);
    const dist=Number.isFinite(opts.distance)?opts.distance:Math.max(120,rel.length());
    const el=Number.isFinite(opts.elevationDeg)?opts.elevationDeg:Math.asin(Math.max(-0.98,Math.min(0.98,rel.z/Math.max(1,rel.length()))))*180/Math.PI;
    let az=Number.isFinite(opts.azimuthDeg)?opts.azimuthDeg:Math.atan2(rel.y,rel.x)*180/Math.PI;
    let last=performance.now();
    function tick(now){
      const dt=Math.min(0.1,(now-last)/1000);
      last=now;
      az+=degPerSec*dt;
      controls.target.copy(tgt);
      camera.position.copy(tgt).add(sphericalOffset(az,el,dist));
      controls.update();
      render();
      cameraAnimFrame=requestAnimationFrame(tick);
    }
    cameraAnimFrame=requestAnimationFrame(tick);
  }
  view('perspective');const observer=new ResizeObserver(resize);observer.observe(host);
  return {update,view,plan,measurement,preflight,drawToolpath,setSpindlePosition,renderDexelStock,clearDexelStock,renderCadTarget,clearCadTarget,renderForceToolpath,clearForceToolpath,highlightForceMove,renderSurfaceMapOverlay,clearSurfaceMapOverlay,renderSurfaceGridPreview,clearSurfaceGridPreview,animateStockFlip,focusStock,startOrbit,stopCameraMotion,onMovePick(cb){movePickCallback=cb},showModel,setMounts(data){mountStatuses=data;drawHoles();render()},pickHoles(callback){holeCallback=callback;host.dataset.picking=String(!!callback);if(!callback){renderer.domElement.style.cursor='auto';renderer.domElement.title='';pointerStart=null}drawHoles();render()},setInsertModel(data){insertModel=data;if(setup)update(setup)},setViseModel(data){viseModel=data;if(setup)update(setup)},setPlateModel(data){plateModel=data;if(setup)update(setup)},dispose(){stopCameraMotion();if(flipAnimFrame){cancelAnimationFrame(flipAnimFrame);flipAnimFrame=null;}observer.disconnect();controls.dispose();clear(world);clear(planGroup);clear(fitGroup);clear(programGroup);clear(forceGroup);clear(highlightGroup);clear(spindleGroup);clear(dexelGroup);clear(cadTargetGroup);clear(surfaceMapGroup);clear(surfaceGridPreviewGroup);clear(holeGroup);spindleRig=null;dexelState=null;cadTargetState=null;forceMoveStats=[];if(modelGroup)disposeObject(modelGroup);renderer.dispose();renderer.domElement.remove();labelLayer.remove()}};
}

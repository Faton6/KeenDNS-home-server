// Run with Node and Playwright installed. All responses are local fixtures.
const {chromium}=require('playwright')
const assert=require('node:assert/strict')
const path=require('node:path')

async function test(browser,width){
 const page=await browser.newPage({viewport:{width,height:780},serviceWorkers:'block'})
 page.setDefaultTimeout(4000)
 const errors=[]
 page.on('pageerror',err=>errors.push(err.message))
 let post={id:2,rev:1,kind:'media',state:'review',targets:{},data:{
  title:'Контрольная подборка',files:['a.jpg','b.jpg'],ig:'Исходный текст',check:'Два файла'}}
 let expire=true,conflict=true,failRead=false
 await page.route('**/*',async route=>{
  const url=new URL(route.request().url())
  assert.equal(url.origin,'https://studio.invalid')
  if(['/', '/ui.js','/ui.css','/study.js','/study.css'].includes(url.pathname)){
   return route.fulfill({path:path.join(__dirname,'web',url.pathname==='/'?'index.html':url.pathname)})
  }
  if(url.pathname==='/state'){
   if(failRead)return route.fulfill({status:503})
   return route.fulfill({json:{posts:[post],counts:{review:1,media:1,scheduled:0},page:Number(url.searchParams.get("page")||1),pages:2,
    channels:{ig:'Тест'},configured:{ig:false},jobs:[],links:[],health:{},media:[0,0],study:null}})
  }
  if(url.pathname==='/action'){
   const req=route.request().postDataJSON()
   assert.equal(req.id,2)
   if(expire){expire=false;return route.fulfill({status:401})}
   if(conflict){conflict=false;return route.fulfill({status:409})}
   if(req.action==='save'){
    assert.deepEqual(req.files,['b.jpg'])
    post={...post,rev:2,data:{...post.data,files:req.files,ig:req.copy.ig}}
   }else{assert.equal(req.action,'reject');failRead=true}
   return route.fulfill({json:{ok:true}})
  }
  if(url.pathname==='/login')return route.fulfill({json:{ok:true}})
  return route.fulfill({status:404})
 })
 await page.goto('https://studio.invalid/#post-2')
 const el=s=>page.locator(s)
 const click=a=>el('#dialog [data-a="'+a+'"]').first().click()
 const zip=()=>el('#zip').getAttribute('href')
 await el('#dialog[open]').waitFor()
 const overflow=await page.evaluate(()=>[document.documentElement,document.querySelector('dialog')].map(e=>e.scrollWidth-e.clientWidth))
 assert.deepEqual(overflow,[0,0])
 assert.equal(await zip(),'/export/2?rev=1')
 assert(await el('#dialog [data-a=save]').isDisabled())
 await click('drop')
 assert.equal(await zip(),null)
 await el('#copy-ig').fill('Новая подпись')
 page.once('dialog',d=>d.dismiss())
 await page.keyboard.press('Escape')
 assert(await el('dialog').isVisible())
 await click('save')
 await el('#password').fill('fixture')
 await el('#login button').click()
 await el('#dialog[open]').waitFor()
 assert.equal(await el('#copy-ig').inputValue(),'Новая подпись')
 assert.equal(await zip(),null)
 await click('save')
 await el('#toast').filter({hasText:'Материал изменился'}).waitFor()
 assert.equal(await el('#copy-ig').inputValue(),'Новая подпись')
 assert.equal(await zip(),null)
 await click('save')
 await el('#zip[href$="rev=2"]').waitFor()
 assert.equal(await el('#shots img').count(),1)
 await click('close')
 await el('[data-a=list][data-id="2"]').click()
 await el('.pager').filter({hasText:'Страница 2 из 2'}).waitFor()
 await el('[data-a=open]').click()
 await click('reject')
 await el('#toast').filter({hasText:'список не обновился'}).waitFor()
 assert.deepEqual(errors,[])
 await page.close()
 console.log('OK',width)
}
;(async()=>{
 const browser=await chromium.launch({headless:true,executablePath:process.env.CHROMIUM})
 try{for(const width of [360,390,768,1440])await test(browser,width)}
 finally{await browser.close()}
})().catch(err=>{console.error(err);process.exitCode=1})

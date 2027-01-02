create proc p_legacy @cid int, @debug bit = 0
as
set nocount on
declare @err int, @n int
select @n = count(*) from orders (nolock) where cid = @cid
if @n = 0 goto done
select o.id, o.amount into #work from orders o with (nolock), customers c where o.cid = c.id and c.id = @cid
if @debug = 1 select * from #work
update o set status = 'legacy' from orders o inner join #work w on w.id = o.id
select @err = @@error
if @err <> 0 goto failed
delete orders from orders o where o.cid = @cid and not exists (select 1 from #work where #work.id = o.id)
select @err = @@error
if @err <> 0 goto failed
insert #work (id) select id from orders where cid = @cid union all select top 1 id from orders
drop table #work
done:
print 'done ' + convert(varchar(10), @n)
return 0
failed:
raiserror ('legacy failed', 16, 1)
return 1
